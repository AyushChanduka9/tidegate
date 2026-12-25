package judge

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"tidegate/internal/keydef"
	"tidegate/internal/rollout"
)

// InstanceLabel is the label that ties an application's metrics to an agent.
const InstanceLabel = "tg_instance"

type Sample struct {
	Labels map[string]string
	Value  float64
}

type Querier interface {
	Query(ctx context.Context, expr string, at time.Time) ([]Sample, error)
}

type Input struct {
	Checks  []keydef.Check
	Targets []rollout.Target
	Now     time.Time
	// BakeStarted bounds the window: earlier traffic was served by a mix of
	// old and new config.
	BakeStarted time.Time
	// RolloutStarted is when the "before" numbers end.
	RolloutStarted time.Time
}

// CheckResult keeps the numbers behind a decision, for one check in one stratum.
type CheckResult struct {
	Check    string                `json:"check"`
	Stratum  string                `json:"stratum"`
	Result   rollout.VerdictResult `json:"result"`
	Reason   string                `json:"reason,omitempty"`
	Against  string                `json:"against"` // "control" or "before"
	Canary   float64               `json:"canary"`  // error rate, or quantile in seconds
	Control  float64               `json:"control"`
	CanaryN  float64               `json:"canary_n"`
	ControlN float64               `json:"control_n"`
	P        float64               `json:"p"`               // ratio checks only
	Alpha    float64               `json:"alpha,omitempty"` // P must be below this to fail
}

// Evaluate judges every check in every stratum separately. A fleet-wide
// average would hide a bug that only hits one software version, and wave 1
// over-represents small strata on purpose.
func Evaluate(ctx context.Context, q Querier, in Input) (rollout.Verdict, []CheckResult) {
	if len(in.Checks) == 0 {
		return rollout.Verdict{Result: rollout.Pass, Reason: "no checks configured, agent reports only"}, nil
	}
	groups := groupByStratum(in.Targets)
	var results []CheckResult
	for _, c := range in.Checks {
		// Each comparison is a chance to be wrong, so they share one budget.
		c.Alpha /= float64(len(in.Checks) * len(groups))
		m, err := load(ctx, q, c, in)
		for _, s := range groups {
			r := CheckResult{Check: c.Name, Stratum: s.name}
			if err != nil {
				r.Result, r.Reason = rollout.Inconclusive, "metrics unavailable: "+err.Error()
			} else {
				judgeStratum(&r, c, s, m)
			}
			results = append(results, r)
		}
	}
	return combine(results), results
}

type stratum struct {
	name            string
	canary, control []string
	applied         []string // canaries that should be sending metrics
}

// groupByStratum keeps instances in the group they were put in. One that
// reverted by itself is still a canary: moving it to control would move its
// errors there too, and hide the problem.
func groupByStratum(targets []rollout.Target) []*stratum {
	byName := map[string]*stratum{}
	var out []*stratum
	for _, t := range targets {
		s := byName[t.Stratum]
		if s == nil {
			s = &stratum{name: t.Stratum}
			byName[t.Stratum] = s
			out = append(out, s)
		}
		if !t.Released() {
			s.control = append(s.control, t.InstanceID)
			continue
		}
		s.canary = append(s.canary, t.InstanceID)
		if t.Status == rollout.Applied {
			s.applied = append(s.applied, t.InstanceID)
		}
	}
	slices.SortFunc(out, func(a, b *stratum) int { return strings.Compare(a.name, b.name) })
	return out
}

// series holds one check's numbers per instance, during the bake and before
// the rollout.
type series struct{ now, before map[string]Buckets }

// A ratio is stored as Buckets too: "bad" under 0 and "total" under +Inf. That
// keeps one code path for loading and grouping.
const badKey = 0.0

func load(ctx context.Context, q Querier, c keydef.Check, in Input) (series, error) {
	window := max(in.Now.Sub(in.BakeStarted), time.Second).Milliseconds()
	at := func(t time.Time) (map[string]Buckets, error) {
		out := map[string]Buckets{}
		add := func(expr string, key func(Sample) (float64, error)) error {
			samples, err := q.Query(ctx, expr, t)
			if err != nil {
				return err
			}
			for _, s := range samples {
				id := s.Labels[InstanceLabel]
				k, err := key(s)
				if err != nil {
					return err
				}
				if out[id] == nil {
					out[id] = Buckets{}
				}
				out[id][k] += s.Value
			}
			return nil
		}
		fixed := func(k float64) func(Sample) (float64, error) {
			return func(Sample) (float64, error) { return k, nil }
		}
		if c.Type == keydef.CheckQuantile {
			expr := fmt.Sprintf(`sum by (%s, le) (increase(%s_bucket[%dms]))`, InstanceLabel, c.Histogram, window)
			return out, add(expr, func(s Sample) (float64, error) { return strconv.ParseFloat(s.Labels["le"], 64) })
		}
		sum := `sum by (%s) (increase(%s[%dms]))`
		if err := add(fmt.Sprintf(sum, InstanceLabel, c.Bad, window), fixed(badKey)); err != nil {
			return nil, err
		}
		return out, add(fmt.Sprintf(sum, InstanceLabel, c.Total, window), fixed(math.Inf(1)))
	}
	var s series
	var err error
	if s.now, err = at(in.Now); err != nil {
		return s, err
	}
	s.before, err = at(in.RolloutStarted)
	return s, err
}

func sum(m map[string]Buckets, ids []string) Buckets {
	out := Buckets{}
	for _, id := range ids {
		for k, v := range m[id] {
			out[k] += v
		}
	}
	return out
}

func judgeStratum(r *CheckResult, c keydef.Check, s *stratum, m series) {
	r.Against = "control"
	canary, control := sum(m.now, s.canary), sum(m.now, s.control)
	canaryBefore := sum(m.before, s.canary)
	if len(s.control) == 0 {
		// The last wave has nobody left to compare with, so the same servers'
		// earlier numbers stand in.
		r.Against, control = "before", canaryBefore
	}
	compare(r, c, canary, control)
	if r.Result == rollout.Fail {
		return
	}
	if silent := missing(m.now, s.applied); silent > 0 {
		r.Result = rollout.Inconclusive
		r.Reason = fmt.Sprintf("%d of %d canary instances send no metrics", silent, len(s.applied))
		return
	}
	if len(s.control) == 0 {
		return
	}
	// Both groups may have got worse, for example because the new config
	// overloads a database that everyone shares.
	var a, b CheckResult
	compare(&a, c, canary, canaryBefore)
	compare(&b, c, control, sum(m.before, s.control))
	if a.Result == rollout.Fail && b.Result == rollout.Fail {
		r.Result = rollout.SharedDamage
		r.Reason = fmt.Sprintf("canary went from %s to %s and control from %s to %s",
			show(c, a.Control), show(c, a.Canary), show(c, b.Control), show(c, b.Canary))
	}
}

func compare(r *CheckResult, c keydef.Check, canary, control Buckets) {
	r.CanaryN, r.ControlN = canary.Total(), control.Total()
	if c.Type == keydef.CheckRatio {
		res := Ratio(Counts{canary[badKey], canary.Total()}, Counts{control[badKey], control.Total()},
			RatioLimits{c.MinRequests, c.MaxAbsIncrease, c.Alpha})
		r.Result, r.P, r.Alpha = res.Result, res.P, c.Alpha
		r.Canary, r.Control = res.Canary.Rate(), res.Control.Rate()
	} else {
		r.Result = rollout.Pass
		if r.CanaryN < c.MinRequests || r.ControlN < c.MinRequests {
			r.Result = rollout.Inconclusive
		} else {
			r.Canary, r.Control = canary.Quantile(c.Quantile), control.Quantile(c.Quantile)
			if r.Canary > r.Control*c.MaxRatio {
				r.Result = rollout.Fail
			}
		}
	}
	switch r.Result {
	case rollout.Inconclusive:
		r.Reason = fmt.Sprintf("%.0f and %.0f requests, need %.0f in each group", r.CanaryN, r.ControlN, c.MinRequests)
	case rollout.Fail:
		r.Reason = fmt.Sprintf("canary %s, %s %s", show(c, r.Canary), r.Against, show(c, r.Control))
	}
}

func show(c keydef.Check, v float64) string {
	if c.Type == keydef.CheckRatio {
		return fmt.Sprintf("%.2f%%", v*100)
	}
	return fmt.Sprintf("%.0fms", v*1000)
}

func missing(m map[string]Buckets, ids []string) int {
	n := 0
	for _, id := range ids {
		if _, ok := m[id][math.Inf(1)]; !ok {
			n++
		}
	}
	return n
}

var severity = []rollout.VerdictResult{rollout.Pass, rollout.Inconclusive, rollout.SharedDamage, rollout.Fail}

func combine(results []CheckResult) rollout.Verdict {
	v := rollout.Verdict{Result: rollout.Pass}
	for _, r := range results {
		if slices.Index(severity, r.Result) > slices.Index(severity, v.Result) {
			v.Result = r.Result
			v.Reason = fmt.Sprintf("%s in %s: %s", r.Check, r.Stratum, r.Reason)
		}
	}
	return v
}

// Prometheus queries the HTTP API.
type Prometheus struct {
	URL    string
	Client *http.Client
}

func NewPrometheus(url string) *Prometheus {
	return &Prometheus{strings.TrimSuffix(url, "/"), &http.Client{Timeout: 5 * time.Second}}
}

func (p *Prometheus) Query(ctx context.Context, expr string, at time.Time) ([]Sample, error) {
	form := url.Values{"query": {expr}, "time": {strconv.FormatFloat(float64(at.UnixMilli())/1000, 'f', 3, 64)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.URL+"/api/v1/query", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := p.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var body struct {
		Status, Error string
		Data          struct {
			ResultType string
			Result     []struct {
				Metric map[string]string
				Value  [2]any
			}
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("prometheus answered %s: %w", resp.Status, err)
	}
	if body.Status != "success" {
		return nil, fmt.Errorf("prometheus: %s", body.Error)
	}
	if body.Data.ResultType != "vector" {
		return nil, fmt.Errorf("prometheus returned a %s, want a vector", body.Data.ResultType)
	}
	out := make([]Sample, 0, len(body.Data.Result))
	for _, r := range body.Data.Result {
		text, _ := r.Value[1].(string)
		v, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil, err
		}
		out = append(out, Sample{r.Metric, v})
	}
	return out, nil
}
