package publisher_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/outbox/publisher"
)

// outageWriter is a database that refuses transactions until back and then ends
// the publisher with the time of its first transaction.
type outageWriter struct {
	back   time.Time
	cancel context.CancelFunc
	late   time.Duration
	last   time.Time
	pauses []time.Duration
}

func (w *outageWriter) Transaction(context.Context, func(*database.Tx) error, ...database.TxOptions) error {
	now := time.Now()
	if !w.last.IsZero() {
		w.pauses = append(w.pauses, now.Sub(w.last))
	}
	w.last = now
	if now.Before(w.back) {
		return database.NewError("transaction", database.Unavailable)
	}
	w.late = now.Sub(w.back)
	w.cancel()
	return nil
}

// Rows can wait minutes for their next attempt. The publisher itself must not: it
// is what finds the rows after the database is back.
func TestPublisherTriesSoonAfterADatabaseOutage(t *testing.T) {
	for name, test := range map[string]struct {
		configure func(*publisher.Config)
		bound     time.Duration
	}{
		"defaults":                 {func(*publisher.Config) {}, 5 * time.Second},
		"shorter maximum delay":    {func(c *publisher.Config) { c.MaxRetryDelay = 2 * time.Second }, 2 * time.Second},
		"longer first retry delay": {func(c *publisher.Config) { c.RetryDelay = 20 * time.Second }, 20 * time.Second},
		"longer idle interval":     {func(c *publisher.Config) { c.MaxPollInterval = 30 * time.Second }, 30 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				writer := &outageWriter{back: time.Now().Add(10 * time.Minute), cancel: cancel}
				config := publisher.DefaultConfig()
				test.configure(&config)
				p, err := publisher.New(writer, config, publisher.Route{Kind: "job", Destination: "jobs", Publish: func(context.Context, publisher.Message) error { return nil }})
				if err != nil {
					t.Fatal(err)
				}
				if err := p.Run(ctx); err != nil {
					t.Fatal(err)
				}
				if writer.late > test.bound {
					t.Fatal("first try after the outage came after", writer.late)
				}
				// The pauses still grow to the bound; a hot loop would hide a missing backoff.
				if longest := writer.pauses[len(writer.pauses)-2]; longest < test.bound/2 || longest > test.bound {
					t.Fatal("pause during the outage", longest, "want up to", test.bound)
				}
			})
		})
	}
}
