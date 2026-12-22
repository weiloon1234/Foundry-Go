// Package tokenbucket shares the monotonic refill arithmetic used by bounded
// owners (plain WebSocket messages and HTTP capture). The caller serializes access
// and selects the observation time.
package tokenbucket

type Bucket struct{ tokens float64 }

func Full(burst int) Bucket { return Bucket{float64(burst)} }

// Wait returns the seconds until Take can succeed, zero when it can now. It
// changes nothing, so a later Take must count the elapsed time itself.
func (b Bucket) Wait(elapsedSeconds float64, rate, burst int) float64 {
	tokens := min(float64(burst), b.tokens+max(0, elapsedSeconds)*float64(rate))
	return max(0, 1-tokens) / float64(rate)
}

func (b *Bucket) Take(elapsedSeconds float64, rate, burst int) bool {
	b.tokens = min(float64(burst), b.tokens+max(0, elapsedSeconds)*float64(rate))
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
