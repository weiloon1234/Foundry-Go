package s3

import (
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/retry"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
)

// CapRetryDelayForTest shortens the backoff between replayed requests without
// changing the number of attempts.
func CapRetryDelayForTest(b *Backend) {
	for _, options := range []*func(*awss3.Options){&b.readRetry, &b.partRetry} {
		prior := *options
		*options = func(o *awss3.Options) {
			prior(o)
			o.Retryer = retry.AddWithMaxBackoffDelay(o.Retryer, time.Millisecond)
		}
	}
}
