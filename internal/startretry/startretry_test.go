package startretry

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestTheLastAttemptReportsWhatItCouldFindOut(t *testing.T) {
	refused := errors.New("refused")
	for name, test := range map[string]struct {
		budget time.Duration
		want   error
	}{
		"cut to a moment":  {120 * time.Millisecond, refused},
		"with enough time": {time.Second, context.DeadlineExceeded},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				attempts := 0
				err := Check{
					Budget: test.budget, Timeout: 5 * time.Second,
					Connect: func(ctx context.Context) error {
						if attempts++; attempts == 1 {
							return refused
						}
						<-ctx.Done()
						return ctx.Err()
					},
					Classify:  func(_ context.Context, err error) error { return err },
					Transient: func(error) bool { return true },
					Record:    func(Record) {},
				}.Run(t.Context())
				if attempts != 2 || !errors.Is(err, test.want) {
					t.Fatalf("%d attempts, %v", attempts, err)
				}
			})
		})
	}
}
