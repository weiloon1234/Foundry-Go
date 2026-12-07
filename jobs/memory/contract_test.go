package memory_test

import (
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/internal/jobtest"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/jobs/memory"
)

func TestSharedJobContract(t *testing.T) {
	jobtest.Run(t, func(t *testing.T, maxRetained int) jobtest.Fixture {
		config := memory.DefaultConfig()
		config.MaxRetained = maxRetained
		f := setupWithConfig(t, 5, config)
		return jobtest.Fixture{Backend: f.backend, Key: f.key, Advance: f.clock.Advance, Expire: func(jobs.Reservation) { f.clock.Advance(time.Minute) }}
	})
}
