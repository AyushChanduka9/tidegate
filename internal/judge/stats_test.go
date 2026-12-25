package judge

import (
	"math"
	"testing"

	"tidegate/internal/rollout"
)

func near(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

func TestFisherP(t *testing.T) {
	// Fisher's own example, a lady tasting tea: 8 cups, 4 of each kind.
	near(t, "4 of 4 against 0 of 4", FisherP(Counts{4, 4}, Counts{0, 4}), 1.0/70)
	near(t, "3 of 4 against 1 of 4", FisherP(Counts{3, 4}, Counts{1, 4}), 17.0/70)
	near(t, "no errors", FisherP(Counts{0, 100}, Counts{0, 100}), 1)
	near(t, "everything fails everywhere", FisherP(Counts{50, 50}, Counts{70, 70}), 1)
	// With one error in total it is the canary's share of the traffic.
	near(t, "one error", FisherP(Counts{1, 300}, Counts{0, 5700}), 0.05)
	if p := FisherP(Counts{12000, 1e6}, Counts{10000, 1e6}); p > 1e-30 || math.IsNaN(p) {
		t.Errorf("large counts: %v", p)
	}
}

func TestRatio(t *testing.T) {
	l := RatioLimits{MinRequests: 200, MaxAbsIncrease: 0.005, Alpha: 0.01}
	for _, c := range []struct {
		name            string
		canary, control Counts
		want            rollout.VerdictResult
	}{
		{"clearly worse", Counts{30, 1000}, Counts{10, 1000}, rollout.Fail},
		{"same", Counts{10, 1000}, Counts{10, 1000}, rollout.Pass},
		{"better", Counts{0, 1000}, Counts{100, 1000}, rollout.Pass},
		{"no errors at all", Counts{0, 1000}, Counts{0, 1000}, rollout.Pass},
		{"significant but tiny", Counts{12000, 1e6}, Counts{10000, 1e6}, rollout.Pass},
		{"large but not significant", Counts{6, 500}, Counts{2, 500}, rollout.Pass},
		// A z-test calls this an outage (z = 2.7). It is two unlucky requests.
		{"two background errors on a small canary", Counts{2, 300}, Counts{6, 6000}, rollout.Pass},
		{"canary too small", Counts{199, 199}, Counts{0, 1000}, rollout.Inconclusive},
		{"control too small", Counts{0, 1000}, Counts{0, 10}, rollout.Inconclusive},
		{"everything broken", Counts{1000, 1000}, Counts{0, 1000}, rollout.Fail},
	} {
		if got := Ratio(c.canary, c.control, l).Result; got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestBucketsQuantile(t *testing.T) {
	b := Buckets{0.1: 50, 0.5: 90, 1: 100, math.Inf(1): 100}
	near(t, "p50", b.Quantile(0.5), 0.1)
	near(t, "p90", b.Quantile(0.9), 0.5)
	near(t, "p95", b.Quantile(0.95), 0.75)
	near(t, "beyond the last bucket", Buckets{1: 0, math.Inf(1): 10}.Quantile(0.5), 1)
	if !math.IsNaN(Buckets{}.Quantile(0.5)) {
		t.Error("no data must be NaN")
	}
}
