package rollout

import (
	"fmt"
	"math"
	"time"
)

type State string

const (
	Pending          State = "PENDING"
	Validating       State = "VALIDATING"
	AwaitingApproval State = "AWAITING_APPROVAL"
	Running          State = "RUNNING"
	Paused           State = "PAUSED"
	RollingBack      State = "ROLLING_BACK"
	Completed        State = "COMPLETED"
	RolledBack       State = "ROLLED_BACK"
	Rejected         State = "REJECTED"
	Cancelled        State = "CANCELLED"
	Superseded       State = "SUPERSEDED"
)

// Terminal states never change again.
func (s State) Terminal() bool {
	switch s {
	case Completed, RolledBack, Rejected, Cancelled, Superseded:
		return true
	}
	return false
}

type Phase string

const (
	NoPhase     Phase = ""
	Dispatching Phase = "DISPATCHING"
	Baking      Phase = "BAKING"
	Judging     Phase = "JUDGING"
)

type TargetStatus string

const (
	Waiting       TargetStatus = "WAITING"
	Assigned      TargetStatus = "ASSIGNED"
	Applied       TargetStatus = "APPLIED"
	Reverted      TargetStatus = "REVERTED"
	TargetRolledB TargetStatus = "ROLLED_BACK"
	Lost          TargetStatus = "LOST"
)

type Rollout struct {
	ID           int64
	State        State
	StateVersion int64
	Machine      bool // the key is written by a generator, so no human is waiting
	Waves        int
	CurrentWave  int
	Phase        Phase
	PhaseStarted time.Time
	Bake         time.Duration
	Extended     bool // the current wave already had its one bake extension
	FailStreak   int  // failing evaluations in a row
	Reason       string
}

type Target struct {
	InstanceID string
	Stratum    string
	Wave       int
	Status     TargetStatus
	LastSeen   time.Time
}

func (t Target) Released() bool { return t.Status != Waiting }

type VerdictResult string

const (
	Pass         VerdictResult = "PASS"
	Fail         VerdictResult = "FAIL"
	Inconclusive VerdictResult = "INCONCLUSIVE"
	// SharedDamage: canary and control both got worse than before the rollout.
	SharedDamage VerdictResult = "SHARED_DAMAGE"
)

type Verdict struct {
	Result VerdictResult
	Reason string
}

// Outcome is what a finished rollout says about the key's source of changes.
type Outcome string

const (
	NoOutcome Outcome = ""
	Success   Outcome = "S"
	Failure   Outcome = "F"
)

type Config struct {
	DispatchTimeout time.Duration // how long an instance may take to report
	LostAfter       time.Duration // silence before an applied instance counts as lost
}

type Input struct {
	Now     time.Time
	Rollout Rollout
	Targets []Target
	// Joiners are matching instances that appeared after the rollout started.
	Joiners []Target
	// Verdict is set when the judge evaluated this step.
	Verdict *Verdict
	// TrustSilence is false just after the control plane or database was
	// unavailable. Then silence says something about us, not about the fleet.
	TrustSilence bool
	Config       Config
}

// Decision lists everything one transition changes. The store applies it in a
// single transaction guarded by Rollout.StateVersion.
type Decision struct {
	Next       Rollout
	Kind       string // event kind, empty when nothing changed
	Release    []string
	Restore    []string
	MarkLost   []string
	AddTargets []Target
	SetStable  bool
	Quarantine bool
	Outcome    Outcome
}

func (d Decision) Changed() bool { return d.Kind != "" }

// Start moves a validated rollout to its first wave.
func Start(r Rollout, targets []Target, now time.Time) Decision {
	if r.Waves == 0 {
		// Nobody receives this key yet, so there is nothing to protect or to
		// learn from. The stable pointer moves and future instances get it.
		r.State = Completed
		r.Reason = "no matching instances"
		return Decision{Next: r, Kind: "completed", SetStable: true, Outcome: Success}
	}
	r.State = Running
	return releaseWave(r, targets, nil, 1, now)
}

// Step looks at a snapshot and returns the next transition, if there is one.
func Step(in Input) Decision {
	r := in.Rollout
	none := Decision{Next: r}
	switch r.State {
	case Running, Paused:
	case RollingBack:
		return stepRollback(in)
	default:
		return none
	}

	// Silence is turned into LOST first, as its own transition, so that the
	// fast path below always acts on facts that are already stored.
	if lost := silent(in); len(lost) > 0 {
		return Decision{Next: r, Kind: "instances_lost", MarkLost: lost}
	}
	if reason := fastPath(r, in.Targets); reason != "" {
		return rollback(r, in.Targets, in.Now, reason, Failure)
	}
	if r.State == Paused {
		return none
	}

	switch r.Phase {
	case Dispatching:
		for _, t := range in.Targets {
			if t.Status == Assigned {
				return none
			}
		}
		r.Phase, r.PhaseStarted, r.FailStreak = Baking, in.Now, 0
		return Decision{Next: r, Kind: "baking"}

	case Baking:
		if d, ok := onBadVerdict(in); ok {
			return d
		}
		if in.Now.Sub(r.PhaseStarted) >= r.Bake {
			r.Phase = Judging
			return Decision{Next: r, Kind: "judging"}
		}
		return clearStreak(in)

	case Judging:
		if in.Verdict == nil {
			return none
		}
		if d, ok := onBadVerdict(in); ok {
			return d
		}
		switch in.Verdict.Result {
		case Pass:
			if r.CurrentWave < r.Waves {
				return releaseWave(r, in.Targets, in.Joiners, r.CurrentWave+1, in.Now)
			}
			r.State, r.Phase, r.Reason = Completed, NoPhase, "all waves passed"
			return Decision{Next: r, Kind: "completed", SetStable: true, Outcome: Success}
		case Inconclusive:
			return onInconclusive(in)
		}
	}
	return none
}

// onBadVerdict handles FAIL and SHARED_DAMAGE. One bad evaluation is not
// enough: the judge looks many times during a bake, and every extra look is
// another chance of a false alarm.
func onBadVerdict(in Input) (Decision, bool) {
	r, v := in.Rollout, in.Verdict
	if v == nil || (v.Result != Fail && v.Result != SharedDamage) {
		return Decision{}, false
	}
	if r.FailStreak == 0 {
		r.FailStreak = 1
		return Decision{Next: r, Kind: "failing_once"}, true
	}
	if v.Result == SharedDamage && !r.Machine {
		return pause(r, "canary and control both got worse: "+v.Reason), true
	}
	return rollback(r, in.Targets, in.Now, "judge: "+v.Reason, Failure), true
}

func clearStreak(in Input) Decision {
	r := in.Rollout
	if in.Verdict == nil || r.FailStreak == 0 {
		return Decision{Next: r}
	}
	r.FailStreak = 0
	return Decision{Next: r, Kind: "recovered"}
}

func onInconclusive(in Input) Decision {
	r := in.Rollout
	if !r.Extended {
		r.Extended, r.Phase, r.PhaseStarted, r.FailStreak = true, Baking, in.Now, 0
		return Decision{Next: r, Kind: "bake_extended"}
	}
	if r.Machine {
		// No outcome: "we could not tell" is not evidence against the
		// generator. Counting it would let a Prometheus outage freeze every
		// machine-written key.
		return rollback(r, in.Targets, in.Now, "inconclusive: "+in.Verdict.Reason, NoOutcome)
	}
	return pause(r, "inconclusive: "+in.Verdict.Reason)
}

func pause(r Rollout, reason string) Decision {
	r.State, r.Reason = Paused, reason
	return Decision{Next: r, Kind: "paused"}
}

func releaseWave(r Rollout, targets, joiners []Target, wave int, now time.Time) Decision {
	r.CurrentWave, r.Phase, r.PhaseStarted = wave, Dispatching, now
	r.Extended, r.FailStreak = false, 0
	r.Reason = ""
	d := Decision{Kind: "wave_released"}
	for _, t := range targets {
		if t.Wave == wave && t.Status == Waiting {
			d.Release = append(d.Release, t.InstanceID)
		}
	}
	if wave == r.Waves {
		for _, j := range joiners {
			j.Wave, j.Status = wave, Assigned
			d.AddTargets = append(d.AddTargets, j)
			d.Release = append(d.Release, j.InstanceID)
		}
	}
	d.Next = r
	return d
}

func rollback(r Rollout, targets []Target, now time.Time, reason string, o Outcome) Decision {
	r.State, r.Phase, r.PhaseStarted, r.Reason = RollingBack, NoPhase, now, reason
	d := Decision{Next: r, Kind: "rolling_back", Quarantine: true, Outcome: o}
	for _, t := range targets {
		if t.Released() {
			d.Restore = append(d.Restore, t.InstanceID)
		}
	}
	return d
}

func stepRollback(in Input) Decision {
	r := in.Rollout
	var waitingFor []string
	for _, t := range in.Targets {
		if t.Status == Assigned || t.Status == Applied {
			waitingFor = append(waitingFor, t.InstanceID)
		}
	}
	if len(waitingFor) == 0 {
		r.State = RolledBack
		return Decision{Next: r, Kind: "rolled_back"}
	}
	if in.TrustSilence && in.Now.Sub(r.PhaseStarted) >= in.Config.DispatchTimeout {
		// Their assignment already points at the old version, so they are
		// corrected as soon as they reconnect.
		return Decision{Next: r, Kind: "instances_lost", MarkLost: waitingFor}
	}
	return Decision{Next: r}
}

func silent(in Input) []string {
	if !in.TrustSilence {
		return nil
	}
	var lost []string
	for _, t := range in.Targets {
		switch t.Status {
		case Assigned:
			if in.Rollout.Phase == Dispatching && in.Now.Sub(in.Rollout.PhaseStarted) >= in.Config.DispatchTimeout {
				lost = append(lost, t.InstanceID)
			}
		case Applied:
			if in.Now.Sub(t.LastSeen) >= in.Config.LostAfter {
				lost = append(lost, t.InstanceID)
			}
		}
	}
	return lost
}

// fastPath returns why the agents' own reports are bad enough to stop.
func fastPath(r Rollout, targets []Target) string {
	released, reverted, lost := 0, 0, 0
	for _, t := range targets {
		if !t.Released() {
			continue
		}
		released++
		switch t.Status {
		case Reverted:
			reverted++
		case Lost:
			lost++
		}
	}
	bad, limit := reverted+lost, 0
	if r.CurrentWave > 1 {
		limit = max(1, int(math.Floor(0.02*float64(released))))
	}
	if bad <= limit {
		return ""
	}
	return fmt.Sprintf("agents: %d reverted and %d lost out of %d released (limit %d in wave %d)",
		reverted, lost, released, limit, r.CurrentWave)
}

type Action string

const (
	Approve Action = "approve"
	Pause   Action = "pause"
	Resume  Action = "resume"
	Abort   Action = "abort"
)

// Human applies a person's decision. Illegal combinations return an error and
// change nothing.
func Human(a Action, r Rollout, targets []Target, now time.Time, reason string) (Decision, error) {
	illegal := fmt.Errorf("cannot %s a rollout that is %s", a, r.State)
	switch a {
	case Approve:
		if r.State != AwaitingApproval {
			return Decision{}, illegal
		}
		return Start(r, targets, now), nil
	case Pause:
		if r.State != Running {
			return Decision{}, illegal
		}
		return pause(r, "paused by a person: "+reason), nil
	case Resume:
		if r.State != Paused {
			return Decision{}, illegal
		}
		// The wave is judged again from the start: numbers from before the
		// pause may be exactly what caused it.
		r.State, r.Reason, r.PhaseStarted, r.Extended, r.FailStreak = Running, "", now, false, 0
		if r.Phase == Judging {
			r.Phase = Baking
		}
		return Decision{Next: r, Kind: "resumed"}, nil
	case Abort:
		switch r.State {
		case Pending, Validating, AwaitingApproval:
			r.State, r.Reason = Cancelled, "aborted: "+reason
			return Decision{Next: r, Kind: "cancelled"}, nil
		case Running, Paused:
			return rollback(r, targets, now, "aborted: "+reason, NoOutcome), nil
		}
		return Decision{}, illegal
	}
	return Decision{}, fmt.Errorf("unknown action %q", a)
}
