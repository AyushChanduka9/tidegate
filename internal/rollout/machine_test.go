package rollout

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
var cfg = Config{DispatchTimeout: time.Minute, LostAfter: 15 * time.Second}

func targets(statuses ...TargetStatus) []Target {
	out := make([]Target, len(statuses))
	for i, s := range statuses {
		out[i] = Target{InstanceID: string(rune('a' + i)), Wave: 1, Status: s, LastSeen: t0}
		if s == Waiting {
			out[i].Wave = 2
		}
	}
	return out
}

func step(r Rollout, ts []Target, after time.Duration, v *Verdict) Decision {
	return Step(Input{Now: t0.Add(after), Rollout: r, Targets: ts, Verdict: v, TrustSilence: true, Config: cfg})
}

func running(phase Phase) Rollout {
	return Rollout{ID: 1, State: Running, Waves: 2, CurrentWave: 1, Phase: phase, PhaseStarted: t0, Bake: 5 * time.Second}
}

func TestStep(t *testing.T) {
	pass, fail := &Verdict{Result: Pass}, &Verdict{Result: Fail, Reason: "x"}
	inc, shared := &Verdict{Result: Inconclusive}, &Verdict{Result: SharedDamage}
	with := func(r Rollout, f func(*Rollout)) Rollout { f(&r); return r }
	machine := func(r *Rollout) { r.Machine = true }
	once := func(r *Rollout) { r.FailStreak = 1 }
	extended := func(r *Rollout) { r.Extended = true }

	cases := []struct {
		name    string
		r       Rollout
		ts      []Target
		after   time.Duration
		v       *Verdict
		kind    string
		state   State
		outcome Outcome
	}{
		{"dispatch waits for reports", running(Dispatching), targets(Assigned, Waiting), time.Second, nil, "", Running, ""},
		{"dispatch done", running(Dispatching), targets(Applied, Waiting), time.Second, nil, "baking", Running, ""},
		{"never reported", running(Dispatching), targets(Assigned, Waiting), time.Minute, nil, "instances_lost", Running, ""},
		{"wave 1 revert", running(Dispatching), targets(Reverted, Waiting), time.Second, nil, "rolling_back", RollingBack, Failure},
		{"wave 1 lost", running(Baking), targets(Lost, Waiting), time.Second, nil, "rolling_back", RollingBack, Failure},
		{"applied then silent", running(Baking), targets(Applied, Waiting), 16 * time.Second, nil, "instances_lost", Running, ""},
		{"pass during bake does not advance", running(Baking), targets(Applied, Waiting), time.Second, pass, "", Running, ""},
		{"bake over", running(Baking), targets(Applied, Waiting), 5 * time.Second, nil, "judging", Running, ""},
		{"one fail is not enough", running(Baking), targets(Applied, Waiting), time.Second, fail, "failing_once", Running, ""},
		{"two fails", with(running(Baking), once), targets(Applied, Waiting), time.Second, fail, "rolling_back", RollingBack, Failure},
		{"fail then pass", with(running(Baking), once), targets(Applied, Waiting), time.Second, pass, "recovered", Running, ""},
		{"judging needs a verdict", running(Judging), targets(Applied, Waiting), time.Second, nil, "", Running, ""},
		{"next wave", running(Judging), targets(Applied, Waiting), time.Second, pass, "wave_released", Running, ""},
		{"inconclusive extends once", running(Judging), targets(Applied, Waiting), time.Second, inc, "bake_extended", Running, ""},
		{"inconclusive again pauses", with(running(Judging), extended), targets(Applied, Waiting), time.Second, inc, "paused", Paused, ""},
		{"inconclusive again, machine key", with(with(running(Judging), extended), machine), targets(Applied, Waiting), time.Second, inc, "rolling_back", RollingBack, NoOutcome},
		{"shared damage pauses", with(running(Baking), once), targets(Applied, Waiting), time.Second, shared, "paused", Paused, ""},
		{"shared damage, machine key", with(with(running(Baking), once), machine), targets(Applied, Waiting), time.Second, shared, "rolling_back", RollingBack, Failure},
		{"paused still protects", with(running(Baking), func(r *Rollout) { r.State = Paused }), targets(Reverted, Waiting), time.Second, nil, "rolling_back", RollingBack, Failure},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := step(c.r, c.ts, c.after, c.v)
			if d.Kind != c.kind || d.Next.State != c.state || d.Outcome != c.outcome {
				t.Fatalf("got kind=%q state=%s outcome=%q, want %q %s %q", d.Kind, d.Next.State, d.Outcome, c.kind, c.state, c.outcome)
			}
		})
	}
}

func TestSilenceIsNotTrustedAfterOurOwnOutage(t *testing.T) {
	in := Input{Now: t0.Add(time.Hour), Rollout: running(Baking), Targets: targets(Applied, Waiting), Config: cfg}
	if d := Step(in); len(d.MarkLost) > 0 {
		t.Fatal("marked instances lost although the control plane itself was down")
	}
}

func TestLaterWavesTolerateTwoPercent(t *testing.T) {
	r := running(Baking)
	r.CurrentWave = 2
	ts := make([]Target, 200)
	for i := range ts {
		ts[i] = Target{InstanceID: string(rune(i)), Wave: 1, Status: Applied, LastSeen: t0}
	}
	for i := range 4 {
		ts[i].Status = Reverted
	}
	if d := step(r, ts, time.Second, nil); d.Changed() {
		t.Fatalf("4 of 200 is within 2%%, got %s", d.Kind)
	}
	ts[4].Status = Reverted
	if d := step(r, ts, time.Second, nil); d.Kind != "rolling_back" {
		t.Fatalf("5 of 200 is over 2%%, got %q", d.Kind)
	}
}

func TestLastWaveIncludesJoiners(t *testing.T) {
	in := Input{Now: t0, Rollout: running(Judging), Targets: targets(Applied, Waiting), Verdict: &Verdict{Result: Pass},
		Joiners: []Target{{InstanceID: "new", Stratum: "all"}}, TrustSilence: true, Config: cfg}
	d := Step(in)
	if len(d.Release) != 2 || len(d.AddTargets) != 1 || d.AddTargets[0].Wave != 2 {
		t.Fatalf("joiner not released with the last wave: %+v", d)
	}
}

func TestHumanActions(t *testing.T) {
	if _, err := Human(Approve, running(Baking), nil, t0, ""); err == nil {
		t.Fatal("approved a running rollout")
	}
	d, err := Human(Abort, running(Baking), targets(Applied, Waiting), t0, "bad")
	if err != nil || d.Next.State != RollingBack || !d.Quarantine || d.Outcome != NoOutcome || len(d.Restore) != 1 {
		t.Fatalf("abort: %+v %v", d, err)
	}
	r := running(Judging)
	r.State = Paused
	d, _ = Human(Resume, r, nil, t0.Add(time.Hour), "")
	if d.Next.Phase != Baking || !d.Next.PhaseStarted.Equal(t0.Add(time.Hour)) {
		t.Fatalf("resume must judge the wave again: %+v", d.Next)
	}
}

func TestBreaker(t *testing.T) {
	run := func(seq string) bool {
		h, trip := "", false
		for _, c := range seq {
			h, trip = RecordOutcome(h, Outcome(c))
		}
		return trip
	}
	for seq, want := range map[string]bool{
		"F": false, "FF": true, "SFSF": false,
		"SFSFSF":          true, // alternating generator: never twice in a row
		"FSSSSSSSSSSFSSF": false,
	} {
		if run(seq) != want {
			t.Errorf("%s: trip=%v, want %v", seq, !want, want)
		}
	}
	if h, trip := RecordOutcome("F", NoOutcome); h != "F" || trip {
		t.Error("an inconclusive rollout must not count")
	}
}
