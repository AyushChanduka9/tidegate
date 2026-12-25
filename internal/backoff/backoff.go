// Package backoff spreads retries out so that a whole fleet that lost the same
// server does not come back in the same instant.
package backoff

import (
	"math/rand/v2"
	"time"
)

// FullJitter returns a random wait between 0 and min(limit, base*2^attempt).
func FullJitter(base, limit time.Duration, attempt int) time.Duration {
	ceiling := limit
	if attempt < 30 {
		ceiling = min(limit, base<<attempt)
	}
	if ceiling <= 0 {
		return 0
	}
	return rand.N(ceiling)
}
