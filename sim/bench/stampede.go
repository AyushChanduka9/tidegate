package bench

import (
	"context"
	"sync"
	"time"

	"tidegate/internal/backoff"
)

// Stampede is a crash loop that ends on many servers at the same moment. Each
// one needs a single read from a shared datastore before it can serve, and a
// failed read means another restart. This is what slowed Google's recovery in
// its largest region.
type Stampede struct {
	Retry        string  `json:"retry"`
	Servers      int     `json:"servers"`
	CapacityRPS  int     `json:"datastore_capacity_per_second"`
	PeakRPS100ms int     `json:"peak_reads_per_100ms"`
	Reads        int     `json:"reads_total"`
	AllUpSec     float64 `json:"all_up_seconds"`
}

// datastore answers perSlot reads per 100 ms and refuses the rest. That is kind:
// a real database gets slower for everybody when it is overloaded.
type datastore struct {
	perSlot  int
	mu       sync.Mutex
	began    time.Time
	arrivals map[int]int
	total    int
}

const slot = 100 * time.Millisecond

func (d *datastore) read() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := int(time.Since(d.began) / slot)
	d.arrivals[n]++
	d.total++
	return d.arrivals[n] <= d.perSlot
}

// RunStampede restarts servers with a fixed delay, or with full jitter.
func RunStampede(ctx context.Context, servers, capacity int, jitter bool, limit time.Duration) Stampede {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	d := &datastore{perSlot: capacity / 10, began: time.Now(), arrivals: map[int]int{}}
	peak := 0
	s := Stampede{Retry: "fixed 1s", Servers: servers, CapacityRPS: capacity}
	if jitter {
		s.Retry = "full jitter"
	}
	var wg sync.WaitGroup
	for range servers {
		wg.Go(func() {
			for attempt := 0; ctx.Err() == nil; attempt++ {
				if d.read() {
					return
				}
				wait := time.Second
				if jitter {
					wait = backoff.FullJitter(time.Second, 30*time.Second, attempt)
				}
				select {
				case <-ctx.Done():
				case <-time.After(wait):
				}
			}
		})
	}
	wg.Wait()
	for _, n := range d.arrivals {
		peak = max(peak, n)
	}
	s.PeakRPS100ms, s.Reads, s.AllUpSec = peak, d.total, time.Since(d.began).Seconds()
	if ctx.Err() != nil {
		s.AllUpSec = -1 // never, within the limit
	}
	return s
}
