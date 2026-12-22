package failuretext

import "testing"

func TestOnlyExactLocalEnvironmentsAreGranted(t *testing.T) {
	for _, environment := range []string{"development", "testing"} {
		if grant, err := Local(environment); err != nil || !grant.Granted() {
			t.Fatal("local environment refused", environment, err)
		}
	}
	for _, environment := range []string{"", "production", "staging", "local", "dev", "test", "Development", "testing "} {
		if grant, err := Local(environment); err == nil || grant.Granted() {
			t.Fatal("non-local environment granted", environment)
		}
	}
}
