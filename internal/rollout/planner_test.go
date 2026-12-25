package rollout

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"
)

func fleet(sizes map[string]int) []Candidate {
	var out []Candidate
	for s, n := range sizes {
		for i := range n {
			out = append(out, Candidate{fmt.Sprintf("%s-%d", s, i), s})
		}
	}
	return out
}

func TestPlanWavesGuarantees(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range 400 {
		sizes := map[string]int{}
		for s := range 1 + rng.IntN(5) {
			sizes[fmt.Sprintf("s%d", s)] = 1 + rng.IntN(200)
		}
		for name, p := range Profiles {
			waves, n := PlanWaves(int64(i), fleet(sizes), p.Percents)
			perWave := map[int]int{}
			first, beforeLast := map[string]int{}, map[string]int{}
			for _, c := range fleet(sizes) {
				w, ok := waves[c.InstanceID]
				if !ok || w < 1 || w > n {
					t.Fatalf("%s: %s has wave %d of %d", name, c.InstanceID, w, n)
				}
				perWave[w]++
				if w == 1 {
					first[c.Stratum]++
				}
				if w < n {
					beforeLast[c.Stratum]++
				}
			}
			for w := 1; w <= n; w++ {
				if perWave[w] == 0 {
					t.Fatalf("%s: wave %d of %d is empty for %v", name, w, n, sizes)
				}
			}
			for s, size := range sizes {
				if first[s] == 0 {
					t.Fatalf("%s: wave 1 misses stratum %s in %v", name, s, sizes)
				}
				if size > 1 && beforeLast[s] == size {
					t.Fatalf("%s: stratum %s fully released before the last wave in %v", name, s, sizes)
				}
			}
		}
	}
}

func TestPlanWavesCumulativeSizes(t *testing.T) {
	waves, n := PlanWaves(7, fleet(map[string]int{"a": 1000}), Profiles["medium"].Percents)
	got := make([]int, n)
	for _, w := range waves {
		got[w-1]++
	}
	if want := []int{10, 90, 400, 500}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestPlanWavesOrderDependsOnRollout(t *testing.T) {
	f := fleet(map[string]int{"a": 100})
	first := func(id int64) string {
		w, _ := PlanWaves(id, f, Profiles["medium"].Percents)
		for k, v := range w {
			if v == 1 {
				return k
			}
		}
		return ""
	}
	seen := map[string]bool{}
	for id := range int64(50) {
		if a, b := first(id), first(id); a != b {
			t.Fatal("plan is not deterministic")
		}
		seen[first(id)] = true
	}
	if len(seen) < 25 {
		t.Fatalf("only %d different servers went first in 50 rollouts", len(seen))
	}
}
