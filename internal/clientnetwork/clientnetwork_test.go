package clientnetwork_test

import (
	"net/netip"
	"testing"

	"github.com/weiloon1234/Foundry-Go/internal/clientnetwork"
)

func TestOneSubscriberIsOneClient(t *testing.T) {
	for address, want := range map[string]string{
		"203.0.113.5":            "203.0.113.5",
		"::ffff:203.0.113.5":     "203.0.113.5",
		"2001:db8:1:2::1":        "2001:db8:1:2::",
		"2001:db8:1:2:ff:ff:f:f": "2001:db8:1:2::",
		"2001:db8:1:3::1":        "2001:db8:1:3::",
		"fe80::1%en0":            "fe80::",
	} {
		if got := clientnetwork.Of(netip.MustParseAddr(address)); got != netip.MustParseAddr(want) {
			t.Errorf("%s counts as %s, want %s", address, got, want)
		}
	}
	if clientnetwork.Of(netip.Addr{}).IsValid() {
		t.Error("an unknown address became a client")
	}
}
