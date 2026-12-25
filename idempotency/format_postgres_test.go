package idempotency

import (
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
)

// A client repeats a request with the key of the first one, also after an upgrade.
// When the namespace, scope or key digest changes, the record is not found and the
// operation runs again. When the fingerprint or the result hash changes, the
// repeated request is refused.
func TestStoredRecordsKeepTheirDigests(t *testing.T) {
	scope, db := testDatabase(t)
	operation := testOperation(t, testStore(t, db, scope.Schema(), nil), "submit")
	if _, err := operation.Run(t.Context(), testScope(t, "caller"), testKey(t, "stored-format-key-0001"), testInput{"one"}, effect); err != nil {
		t.Fatal(err)
	}
	var got [5]string
	if err := database.ScanOne(t.Context(), db, `SELECT namespace, scope_digest, key_digest, fingerprint, result_hash FROM foundry_idempotency`, nil, &got[0], &got[1], &got[2], &got[3], &got[4]); err != nil {
		t.Fatal(err)
	}
	for i, want := range [5]string{
		"130909c94b175f863a524a8d26aa708ea83642815c2c8938e5d3827ed319d2a2",
		"a34ad881e909a44683cd8a9be66361ff8e39c942790a733e7bfcc505eb311f8d",
		"8e2e68b05d4051bb8ed86ae7dbe8b5bc29f5410acb97953eb813d163d6b76c41",
		"4a3e4387d96a196f1ace6859888f7d31cc99030ecbd26bbaa704bd486fcbe173",
		"85955800ec17a7cce5901d26fce155b41f3f83270ae233174742067709439073",
	} {
		if got[i] != want {
			t.Errorf("digest %d of a stored record changed: %s", i, got[i])
		}
	}
}
