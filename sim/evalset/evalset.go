// Package evalset measures whether the risk score picks out harmful changes.
package evalset

import (
	"context"
	_ "embed"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/goccy/go-yaml"

	"tidegate/internal/guard"
	"tidegate/internal/keydef"
	"tidegate/internal/review"
	"tidegate/internal/risk"
)

//go:embed cases.yaml
var casesYAML []byte

type change struct {
	Find  string `yaml:"find"`
	Put   string `yaml:"put"`
	Times int    `yaml:"times"`
}

type key struct {
	Key       string         `yaml:"key"`
	About     string         `yaml:"about"`
	From      string         `yaml:"from"`
	Format    string         `yaml:"format"`
	Source    string         `yaml:"source"`
	Consumers map[string]int `yaml:"consumers"`
	Share     float64        `yaml:"share"`
	Schema    bool           `yaml:"schema"`
	Checks    bool           `yaml:"checks"`
	Days      float64        `yaml:"days"`
	Past      []int          `yaml:"past"`
	Base      string         `yaml:"base"`
	Harmful   *change        `yaml:"harmful"`
	Harmless  []change       `yaml:"harmless"`
}

// Case is one labelled change.
type Case struct {
	Harmful bool
	From    string // the postmortem behind a harmful change
	Def     *keydef.Definition
	Before  []byte
	After   []byte
	Signals risk.Signals
}

// Load builds the cases and refuses a file in which a change does nothing.
func Load() ([]Case, error) {
	var file struct {
		Keys []key `yaml:"keys"`
	}
	if err := yaml.UnmarshalWithOptions(casesYAML, &file, yaml.Strict()); err != nil {
		return nil, err
	}
	var out []Case
	for _, k := range file.Keys {
		def := &keydef.Definition{Key: k.Key, Env: "prod", Description: k.About, Format: k.Format, Source: k.Source}
		if def.Format == "" {
			def.Format = "json"
		}
		if def.Source == "" {
			def.Source = keydef.SourceHuman
		}
		var tiers []int
		for _, name := range slices.Sorted(maps.Keys(k.Consumers)) {
			def.Consumers = append(def.Consumers, keydef.Consumer{Service: name, Tier: k.Consumers[name]})
			tiers = append(tiers, k.Consumers[name])
		}
		add := func(c change, harmful bool) error {
			if strings.Count(k.Base, c.Find) != 1 {
				return fmt.Errorf("%s: %q must occur exactly once", k.Key, c.Find)
			}
			put := c.Put
			if c.Times > 1 {
				put = strings.Repeat(put+",", c.Times-1) + put
			}
			cs := Case{Harmful: harmful, Def: def, Before: []byte(k.Base), After: []byte(strings.Replace(k.Base, c.Find, put, 1))}
			if harmful {
				cs.From = k.From
			}
			// A change that no longer parses would be stopped by the format
			// guard and never be scored.
			if err := guard.Check(def, cs.After, cs.Before); err != nil {
				return fmt.Errorf("%s: %w", k.Key, err)
			}
			cs.Signals = risk.Signals{ConsumerTiers: tiers, FleetShare: k.Share, ChangeSize: guard.ChangeSize(cs.Before, cs.After), PastChangeSizes: k.Past,
				HasSchema: k.Schema, HasChecks: k.Checks, DaysSinceChanged: k.Days}
			if cs.Signals.ChangeSize == 0 && def.Format != "text" {
				return fmt.Errorf("%s: %q changes nothing", k.Key, c.Find)
			}
			out = append(out, cs)
			return nil
		}
		if k.Harmful != nil {
			if err := add(*k.Harmful, true); err != nil {
				return nil, err
			}
		}
		for _, c := range k.Harmless {
			if err := add(c, false); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// Quality says how well scores separate harmful from harmless changes.
type Quality struct {
	// InTop is how many harmful changes are in the riskiest 20%. Changes that
	// tie at the edge count for their share of the places left, so it can be a
	// fraction. Picking at random gives 4 of 20.
	InTop float64 `json:"harmful_in_riskiest_20_percent"`
	// SameKey is how often a harmful change scored above a harmless one on the
	// same key, with ties as half. 0.5 is a coin.
	SameKey float64 `json:"harmful_above_harmless_on_same_key"`
	// Overall is the same over all pairs, better known as AUC.
	Overall float64 `json:"harmful_above_harmless_overall"`
}

type Row struct {
	Key         string `json:"key"`
	Harmful     bool   `json:"harmful"`
	From        string `json:"modelled_on,omitempty"`
	Plain       int    `json:"plain_score"`
	Reviewed    *int   `json:"reviewed_score,omitempty"`
	ReviewError string `json:"review_error,omitempty"`
}

type Result struct {
	Cases        int      `json:"cases"`
	Harmful      int      `json:"harmful"`
	Plain        Quality  `json:"plain"`
	Reviewed     *Quality `json:"reviewed,omitempty"`
	Reviewer     string   `json:"reviewer,omitempty"`
	ReviewErrors int      `json:"review_errors"`
	MeasuredUnix int64    `json:"measured_unix"`
	Rows         []Row    `json:"rows"`
}

// Run scores every case, and asks the reviewer too when there is one.
func Run(ctx context.Context, rv review.Reviewer) (Result, error) {
	cases, err := Load()
	if err != nil {
		return Result{}, err
	}
	res := Result{Cases: len(cases), MeasuredUnix: time.Now().Unix()}
	plain, reviewed := make([]int, len(cases)), make([]int, len(cases))
	for i, c := range cases {
		a := risk.Default.Score(c.Signals)
		plain[i] = a.Score
		row := Row{Key: c.Def.Key, Harmful: c.Harmful, From: c.From, Plain: a.Score}
		if c.Harmful {
			res.Harmful++
		}
		if rv != nil {
			a = review.Apply(ctx, rv, risk.Default, a, review.Request{Def: c.Def, Stable: c.Before, Content: c.After})
			reviewed[i], row.Reviewed, row.ReviewError = a.Score, &a.Score, a.Reviewer.Error
			if a.Reviewer.Error != "" {
				res.ReviewErrors++
			}
		}
		res.Rows = append(res.Rows, row)
	}
	res.Plain = Measure(cases, plain)
	if rv != nil {
		q := Measure(cases, reviewed)
		res.Reviewed, res.Reviewer = &q, rv.Name()
	}
	return res, nil
}

// Measure compares scores with labels.
func Measure(cases []Case, score []int) Quality {
	var q Quality
	places := len(cases) / 5
	sorted := slices.Sorted(slices.Values(score))
	edge := sorted[len(sorted)-places] // the lowest score that still gets a place
	above, atEdge, harmfulAtEdge := 0, 0, 0
	for i, s := range score {
		switch {
		case s > edge:
			above++
			if cases[i].Harmful {
				q.InTop++
			}
		case s == edge:
			atEdge++
			if cases[i].Harmful {
				harmfulAtEdge++
			}
		}
	}
	q.InTop += float64(harmfulAtEdge) * float64(places-above) / float64(atEdge)

	var all, allN, same, sameN float64
	for i, a := range cases {
		for j, b := range cases {
			if !a.Harmful || b.Harmful {
				continue
			}
			win := 0.0
			if score[i] > score[j] {
				win = 1
			} else if score[i] == score[j] {
				win = 0.5
			}
			all, allN = all+win, allN+1
			if a.Def.Key == b.Def.Key {
				same, sameN = same+win, sameN+1
			}
		}
	}
	q.Overall, q.SameKey = all/allN, same/sameN
	return q
}
