// Package risk turns facts about a change into a score and a rollout profile.
// It looks mostly at who consumes the key, not at the text of the diff.
package risk

import (
	"math"
	"slices"
)

type Signals struct {
	ConsumerTiers    []int
	FleetShare       float64 // 0..1, share of the environment that gets the key
	ChangeSize       int
	PastChangeSizes  []int
	RecentRollbacks  int // last 30 days
	HasSchema        bool
	HasChecks        bool
	DaysSinceChanged float64 // negative when the key never changed
}

type Factor struct {
	Name   string `json:"name"`
	Points int    `json:"points"`
}

type Assessment struct {
	Score    int       `json:"score"`
	Factors  []Factor  `json:"factors"`
	Profile  string    `json:"profile"`
	Reviewer *Reviewed `json:"reviewer,omitempty"`
}

type Concern struct {
	Path        string `json:"path"`
	Why         string `json:"why"`
	FailureMode string `json:"failure_mode"`
}

// Reviewed is what an optional reviewer added. Error is set when it failed and
// the plain score was used.
type Reviewed struct {
	Name     string    `json:"name"`
	Delta    int       `json:"risk_delta"`
	Summary  string    `json:"summary,omitempty"`
	Concerns []Concern `json:"concerns,omitempty"`
	Error    string    `json:"error,omitempty"`
}

type Weights struct {
	Tier1, Tier2     int
	FleetShareMax    int
	ConsumersMax     int
	LargeDiff        int
	Rollback         int
	RollbackMax      int
	NoSchema         int
	NoChecks         int
	Dormant          int
	DormantDays      float64
	MaxReviewerDelta int
}

var Default = Weights{
	Tier1: 25, Tier2: 10, FleetShareMax: 20, ConsumersMax: 10, LargeDiff: 15,
	Rollback: 10, RollbackMax: 20, NoSchema: 10, NoChecks: 10,
	Dormant: 5, DormantDays: 90, MaxReviewerDelta: 30,
}

func (w Weights) Score(s Signals) Assessment {
	var a Assessment
	add := func(name string, points int) {
		if points > 0 {
			a.Factors = append(a.Factors, Factor{name, points})
			a.Score += points
		}
	}
	if len(s.ConsumerTiers) > 0 {
		switch slices.Min(s.ConsumerTiers) {
		case 1:
			add("a tier 1 service consumes it", w.Tier1)
		case 2:
			add("a tier 2 service consumes it", w.Tier2)
		}
	}
	add("share of the fleet that receives it", int(math.Round(s.FleetShare*float64(w.FleetShareMax))))
	add("number of consuming services", min(2*len(s.ConsumerTiers), w.ConsumersMax))
	if largerThanUsual(s.ChangeSize, s.PastChangeSizes) {
		add("larger than 95% of this key's past changes", w.LargeDiff)
	}
	add("rolled back in the last 30 days", min(w.Rollback*s.RecentRollbacks, w.RollbackMax))
	if !s.HasSchema {
		add("no schema attached", w.NoSchema)
	}
	if !s.HasChecks {
		add("no health checks attached", w.NoChecks)
	}
	if s.DaysSinceChanged > w.DormantDays {
		add("not changed in 90 days", w.Dormant)
	}
	a.Score = min(a.Score, 100)
	a.Profile = ProfileFor(a.Score)
	return a
}

// largerThanUsual needs some history: with fewer than 5 past changes there is
// no "usual" to compare with, and the signal would fire on every young key.
func largerThanUsual(size int, past []int) bool {
	if len(past) < 5 {
		return false
	}
	smaller := 0
	for _, p := range past {
		if p < size {
			smaller++
		}
	}
	return float64(smaller) > 0.95*float64(len(past))
}

func ProfileFor(score int) string {
	switch {
	case score >= 85:
		return "critical"
	case score >= 60:
		return "high"
	case score >= 30:
		return "medium"
	}
	return "low"
}

// AddReview applies a reviewer's opinion. The delta is clamped so it can only
// raise the score: config text is untrusted input to that reviewer.
func (w Weights) AddReview(a Assessment, r Reviewed) Assessment {
	r.Delta = min(max(r.Delta, 0), w.MaxReviewerDelta)
	if r.Error != "" {
		r.Delta = 0
	}
	a.Reviewer = &r
	a.Score = min(a.Score+r.Delta, 100)
	a.Profile = ProfileFor(a.Score)
	return a
}

var order = []string{"low", "medium", "high", "critical"}

// Stricter returns the more careful of two profiles. A key's fixed profile is
// a floor that a reviewer can raise and nothing can lower.
func Stricter(a, b string) string {
	if slices.Index(order, b) > slices.Index(order, a) {
		return b
	}
	return a
}
