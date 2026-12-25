package reporting_test

import (
	"testing"

	"foundry.test/consumer/reporting"
)

func TestRestrictedLevelsDeclareTheirCapabilities(t *testing.T) {
	if err := reporting.RestrictedLevels.Validate(); err != nil {
		t.Fatal(err)
	}
}
