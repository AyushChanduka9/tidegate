package dst

import (
	"flag"
	"testing"
)

var seeds = flag.Int("dst.seeds", 3000, "number of simulated histories")

func TestRulesHold(t *testing.T) {
	var total Stats
	for seed := range uint64(*seeds) {
		s, err := Run(seed, 600, Healthy)
		if err != nil {
			t.Fatal(err)
		}
		total.Steps += s.Steps
		total.Rollouts += s.Rollouts
		total.Completed += s.Completed
	}
	t.Logf("%d histories, %d events, %d finished rollouts of which %d completed, no rule broken", *seeds, total.Steps, total.Rollouts, total.Completed)
}

// The harness is only worth something if it notices broken code.
func TestHarnessCatchesEveryMutant(t *testing.T) {
	for _, m := range Mutants {
		t.Run(string(m), func(t *testing.T) {
			for seed := range uint64(2000) {
				if _, err := Run(seed, 600, m); err != nil {
					t.Logf("caught by seed %d: %.140s", seed, err)
					return
				}
			}
			t.Fatal("2000 histories did not reveal the bug")
		})
	}
}
