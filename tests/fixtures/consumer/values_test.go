package consumer_test

import "time"

import (
	"encoding/json"
	"testing"

	"foundry.test/consumer"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/value"
)

type ProfilePatch struct {
	Birthday value.Optional[value.Nullable[temporal.Date]] `json:"birthday,omitzero"`
}

func TestStoredNullIsLeftOutOfTheResponse(t *testing.T) {
	for want, stored := range map[string]value.Nullable[string]{`{}`: value.Null[string](), `{"phone":""}`: value.Of(""), `{"phone":"123"}`: value.Of("123")} {
		if data, err := json.Marshal(consumer.NewContact(stored)); err != nil || string(data) != want {
			t.Fatalf("contact: %s, %v; want %s", data, err, want)
		}
	}
}

func TestPublicValuesPreserveOwnershipAndPatchMeaning(t *testing.T) {
	user, err := consumer.NewUser(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if user.ID.IsZero() {
		t.Fatal("generated identity is zero")
	}
	date, err := temporal.ParseDate("2000-02-29")
	if err != nil {
		t.Fatal(err)
	}
	patch := ProfilePatch{Birthday: value.Set(value.Of(date))}
	data, err := json.Marshal(patch)
	if err != nil || string(data) != `{"birthday":"2000-02-29"}` {
		t.Fatalf("typed patch: %s %v", data, err)
	}
	if err := json.Unmarshal([]byte(`{"birthday":null}`), &patch); err != nil {
		t.Fatal(err)
	}
	birthday, present := patch.Birthday.Get()
	if !present || !birthday.IsNull() {
		t.Fatal("null became missing")
	}
}
