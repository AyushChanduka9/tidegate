package judge

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"tidegate/internal/keydef"
	"tidegate/internal/rollout"
)

var start = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// fakeProm answers with bad/total per instance, separately for "before".
type fakeProm struct {
	now, before map[string]Counts
	err         error
}

func (f fakeProm) Query(_ context.Context, expr string, at time.Time) ([]Sample, error) {
	src := f.now
	if at.Equal(start) {
		src = f.before
	}
	var out []Sample
	for id, c := range src {
		v := c.Total
		if strings.Contains(expr, "bad") {
			v = c.Bad
		}
		out = append(out, Sample{map[string]string{InstanceLabel: id}, v})
	}
	return out, f.err
}

func eval(f fakeProm, ts ...rollout.Target) rollout.Verdict {
	v, _ := Evaluate(context.Background(), f, Input{
		Checks:  []keydef.Check{{Name: "errors", Type: "ratio", Bad: "bad", Total: "total", MinRequests: 100, MaxAbsIncrease: 0.01, Alpha: 0.01}},
		Targets: ts, Now: start.Add(time.Minute), BakeStarted: start.Add(30 * time.Second), RolloutStarted: start,
	})
	return v
}

func tg(id, stratum string, s rollout.TargetStatus) rollout.Target {
	return rollout.Target{InstanceID: id, Stratum: stratum, Status: s}
}

func TestEvaluate(t *testing.T) {
	ok, bad := Counts{1, 1000}, Counts{500, 1000}
	healthy := map[string]Counts{"a": ok, "b": ok, "c": ok, "d": ok}
	with := func(id string, c Counts) map[string]Counts {
		m := map[string]Counts{}
		for k, v := range healthy {
			m[k] = v
		}
		m[id] = c
		return m
	}
	two := []rollout.Target{tg("a", "v1", rollout.Applied), tg("b", "v1", rollout.Waiting), tg("c", "v2", rollout.Applied), tg("d", "v2", rollout.Waiting)}

	for _, c := range []struct {
		name string
		f    fakeProm
		ts   []rollout.Target
		want rollout.VerdictResult
	}{
		{"healthy", fakeProm{now: healthy, before: healthy}, two, rollout.Pass},
		{"one stratum broken", fakeProm{now: with("a", bad), before: healthy}, two, rollout.Fail},
		{"reverted instance still counts as canary", fakeProm{now: with("a", bad), before: healthy},
			[]rollout.Target{tg("a", "v1", rollout.Reverted), tg("b", "v1", rollout.Waiting)}, rollout.Fail},
		{"prometheus down", fakeProm{err: errors.New("down")}, two, rollout.Inconclusive},
		{"last wave against itself, fine", fakeProm{now: healthy, before: healthy}, []rollout.Target{tg("a", "v1", rollout.Applied)}, rollout.Pass},
		{"last wave against itself, worse", fakeProm{now: with("a", bad), before: healthy}, []rollout.Target{tg("a", "v1", rollout.Applied)}, rollout.Fail},
		{"both groups worse", fakeProm{now: map[string]Counts{"a": bad, "b": bad}, before: healthy},
			[]rollout.Target{tg("a", "v1", rollout.Applied), tg("b", "v1", rollout.Waiting)}, rollout.SharedDamage},
		{"new server without history", fakeProm{now: healthy, before: map[string]Counts{}}, []rollout.Target{tg("a", "v1", rollout.Applied)}, rollout.Inconclusive},
	} {
		if got := eval(c.f, c.ts...); got.Result != c.want {
			t.Errorf("%s: %s (%s), want %s", c.name, got.Result, got.Reason, c.want)
		}
	}
}

func TestSilentCanaryIsNotHealthy(t *testing.T) {
	ok := Counts{1, 1000}
	f := fakeProm{now: map[string]Counts{"a": ok, "ctl": ok}, before: map[string]Counts{"a": ok, "gone": ok, "ctl": ok}}
	v := eval(f, tg("a", "v1", rollout.Applied), tg("gone", "v1", rollout.Applied), tg("ctl", "v1", rollout.Waiting))
	if v.Result != rollout.Inconclusive || !strings.Contains(v.Reason, "send no metrics") {
		t.Fatalf("%+v", v)
	}
}
