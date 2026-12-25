// Package rollout decides what a rollout does next. It performs no I/O and
// never reads a clock, so every path can be tested with generated histories.
package rollout

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"slices"
	"time"
)

type Profile struct {
	Name          string
	Percents      []float64 // cumulative share of the fleet after each wave
	Bake          time.Duration
	NeedsApproval bool
}

// Profiles are the starting values from the design. Wave 1 always holds at
// least one instance per stratum, so 0% means "one per stratum".
var Profiles = map[string]Profile{
	"low":       {"low", []float64{5, 50, 100}, time.Minute, false},
	"medium":    {"medium", []float64{1, 10, 50, 100}, 3 * time.Minute, false},
	"high":      {"high", []float64{1, 5, 25, 50, 100}, 10 * time.Minute, false},
	"critical":  {"critical", []float64{1, 5, 25, 50, 100}, 10 * time.Minute, true},
	"emergency": {"emergency", []float64{0, 100}, 30 * time.Second, true},
}

type Candidate struct {
	InstanceID string
	Stratum    string
}

// PlanWaves assigns every candidate a wave, numbered from 1, and returns the
// number of waves. Guarantees:
//   - wave 1 holds at least one instance of every stratum;
//   - no stratum is fully released before the last wave, unless it has one instance;
//   - no wave is empty, so small fleets get fewer waves instead of idle bakes;
//   - order inside a stratum depends on the rollout, so the same servers are
//     not always the first to take the risk.
func PlanWaves(rolloutID int64, cands []Candidate, percents []float64) (map[string]int, int) {
	waves := make(map[string]int, len(cands))
	if len(cands) == 0 {
		return waves, 0
	}
	byStratum := map[string][]string{}
	for _, c := range cands {
		byStratum[c.Stratum] = append(byStratum[c.Stratum], c.InstanceID)
	}
	last := len(percents)
	for _, ids := range byStratum {
		slices.SortFunc(ids, func(a, b string) int {
			return cmp.Or(cmp.Compare(orderHash(rolloutID, a), orderHash(rolloutID, b)), cmp.Compare(a, b))
		})
		released := 0
		for w := 1; w <= last; w++ {
			upTo := len(ids)
			if w < last {
				upTo = int(math.Ceil(percents[w-1] / 100 * float64(len(ids))))
				upTo = min(max(upTo, 1), max(len(ids)-1, 1))
			}
			for ; released < upTo; released++ {
				waves[ids[released]] = w
			}
		}
	}
	return compact(waves)
}

func compact(waves map[string]int) (map[string]int, int) {
	used := map[int]bool{}
	for _, w := range waves {
		used[w] = true
	}
	order := make([]int, 0, len(used))
	for w := range used {
		order = append(order, w)
	}
	slices.Sort(order)
	renumber := make(map[int]int, len(order))
	for i, w := range order {
		renumber[w] = i + 1
	}
	for id, w := range waves {
		waves[id] = renumber[w]
	}
	return waves, len(order)
}

func orderHash(rolloutID int64, instanceID string) uint64 {
	h := sha256.New()
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(rolloutID))
	h.Write(b[:])
	h.Write([]byte(instanceID))
	return binary.BigEndian.Uint64(h.Sum(nil))
}
