package risk

import "testing"

func TestScore(t *testing.T) {
	worst := Default.Score(Signals{ConsumerTiers: []int{3, 1, 2, 2, 2, 2}, FleetShare: 1, ChangeSize: 100,
		PastChangeSizes: []int{1, 2, 3, 4, 5}, RecentRollbacks: 9, DaysSinceChanged: 91})
	if worst.Score != 25+20+10+15+20+10+10+5 && worst.Score != 100 || worst.Profile != "critical" {
		t.Fatalf("%+v", worst)
	}
	if a := Default.Score(Signals{HasSchema: true, HasChecks: true}); a.Score != 0 || a.Profile != "low" {
		t.Fatalf("%+v", a)
	}
}

func TestYoungKeyHasNoUsualSize(t *testing.T) {
	if largerThanUsual(1000, []int{1, 1, 1, 1}) {
		t.Fatal("four changes are not a history")
	}
}

func TestReviewerCanOnlyAddRisk(t *testing.T) {
	base := Default.Score(Signals{ConsumerTiers: []int{1}, HasSchema: true, HasChecks: true})
	for delta, want := range map[int]int{-100: 27, 0: 27, 15: 42, 5000: 57} {
		if got := Default.AddReview(base, Reviewed{Delta: delta}).Score; got != want {
			t.Errorf("delta %d: score %d, want %d", delta, got, want)
		}
	}
	if got := Default.AddReview(base, Reviewed{Delta: 30, Error: "timeout"}).Score; got != 27 {
		t.Errorf("a failed review changed the score to %d", got)
	}
	if Stricter("high", "low") != "high" || Stricter("low", "high") != "high" {
		t.Error("Stricter must never relax")
	}
}
