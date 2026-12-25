package infrastructure

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
)

// The deploy tools write the whole connection collection, so a server can only set the value of the family.
func TestSlowQueryThresholdOfTheFamilyAppliesToConnectionsWithoutTheirOwn(t *testing.T) {
	own := DefaultConnectionSettings()
	own.SlowQueryThreshold = 20 * time.Millisecond
	settings := DefaultDatabaseSettings()
	settings.Connections = DatabaseConnections{"default": DefaultConnectionSettings(), "reports": own}
	if threshold := settings.routing("default").SlowQueryThreshold; threshold != 0 {
		t.Fatal("slow statements are logged without a setting", threshold)
	}
	settings.SlowQueryThreshold = time.Second
	if first, second := settings.routing("default").SlowQueryThreshold, settings.routing("reports").SlowQueryThreshold; first != time.Second || second != own.SlowQueryThreshold {
		t.Fatal("wrong threshold", first, second)
	}
	if settings.Connections["default"].SlowQueryThreshold != 0 {
		t.Fatal("the settings of the connection changed")
	}

	all := DefaultSettings()
	all.Database.SlowQueryThreshold = -time.Second
	if err := all.Validate(); !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "database.slow_query_threshold must not be negative") {
		t.Fatal("a negative threshold was accepted", err)
	}
}
