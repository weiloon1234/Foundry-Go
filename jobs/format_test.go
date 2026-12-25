package jobs_test

import (
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/secret"
)

// Queues, outbox rows and archives keep these values while an application is
// upgraded. A change makes a waiting encrypted job unreadable, or lets a second
// job pass a uniqueness window that is still open.
func TestStoredJobsKeepTheirFormat(t *testing.T) {
	key, err := encryption.ParseKey("primary", secret.New("AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"))
	if err != nil {
		t.Fatal(err)
	}
	ring, err := encryption.NewKeyring(key.ID(), key)
	if err != nil {
		t.Fatal(err)
	}
	unique, err := jobs.NewUniqueKey[payload]("order:7")
	if err != nil {
		t.Fatal(err)
	}
	definition := jobs.Define[payload]("work", 1, jobs.DefaultPolicy("default")).Encrypted(ring)
	pending, err := definition.Capture(t.Context(), payload{}, jobs.Options[payload]{Unique: jobs.Unique[payload]{Key: unique, For: time.Hour}})
	if err != nil {
		t.Fatal(err)
	}
	if got := pending.Envelope().Uniqueness().Digest; got != "6ce799407f9606e968b422ec8738494317224054a03ba9b7bb8a5aec02ce3b92" {
		t.Error("the digest of a uniqueness key changed", got)
	}

	data, err := pending.Envelope().MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := jobs.DecodeEnvelope([]byte(strings.Replace(string(data), pending.Envelope().PayloadJSON(), `"fg1:primary:oKGio6SlpqeoqaqrnToQTCeubsxAX_zxZBuyulKWe2Pm2DAJ-C5Q5xPeECOvC8H3E9VlMnU6GL8qd8zhq7s"`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	opened, err := definition.Payload(t.Context(), stored)
	if err != nil || opened.Labels["card"] != "stored value" {
		t.Error("an encrypted payload of an earlier release is not readable", err)
	}
}
