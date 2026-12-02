// Package tokenbucket shares the monotonic refill arithmetic used by bounded
// transport owners. The caller serializes access and selects the observation time.
package tokenbucket

type Bucket struct{ tokens float64 }

func Full(burst int) Bucket { return Bucket{float64(burst)} }

func (b *Bucket) Take(elapsedSeconds float64, rate, burst int) bool {
	b.tokens = min(float64(burst), b.tokens+max(0, elapsedSeconds)*float64(rate))
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
