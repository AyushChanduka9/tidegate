// Package dst runs the real wave planner, state machine and circuit breaker
// inside a deterministic model of everything around them: two control plane
// replicas with stale snapshots, a network that drops, repeats and reorders
// messages, crashing agents and lying clocks. One seed gives one history, so a
// failure can be replayed exactly.
//
// The database is modelled by what the design relies on: a compare-and-set on
// state_version and the unique index on active rollouts. The integration tests
// check that real Postgres gives the same guarantees.
package dst

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"tidegate/internal/rollout"
)

// Mutant switches off one safety mechanism. The harness has to notice each of
// them, otherwise its silence would prove nothing.
type Mutant string

const (
	Healthy          Mutant = ""
	NoCompareAndSet  Mutant = "no-compare-and-set"
	NoGenerations    Mutant = "agents-ignore-generation"
	NoQuarantine     Mutant = "no-quarantine"
	GuessWhenBlind   Mutant = "missing-data-counts-as-pass"
	JoinersGetNew    Mutant = "joiners-get-the-new-version-early"
	NoStrata         Mutant = "wave-1-ignores-strata"
	EagerStable      Mutant = "stable-moves-before-completion"
	DropOnDisconnect Mutant = "reports-are-not-resent"
)

var Mutants = []Mutant{NoCompareAndSet, NoGenerations, NoQuarantine, GuessWhenBlind,
	JoinersGetNew, NoStrata, EagerStable, DropOnDisconnect}

type assignment struct {
	version, generation int64
	rollout             int64
}

type agent struct {
	id, stratum string
	up          bool
	running     int64
	generation  int64
	refused     map[int64]int64 // version -> rollout that it failed in
	last        *report         // resent after a reconnect
}

type report struct {
	agent      string
	version    int64
	generation int64
	reverted   bool
}

type snapshot struct {
	r       rollout.Rollout
	from    int64
	to      int64
	targets []rollout.Target
}

type world struct {
	rng    *rand.Rand
	mutant Mutant
	now    time.Time
	chaos  float64 // 0 to 1: histories range from calm to hostile

	agents  map[string]*agent
	order   []string
	assign  map[string]assignment
	stable  int64
	nextVer int64
	bad     map[int64]string // version -> stratum it breaks, "" when harmless
	quarant map[int64]bool

	nextID  int64
	active  *snapshot
	pending int64 // newest waiting version, 0 when none
	history string
	frozen  bool

	toAgent  []assignMsg
	toServer []report
	stale    [2]*snapshot // what each replica last read

	wavesReleased map[string]int // "rollout/wave" -> times
	lastVerdict   map[int64]rollout.VerdictResult
	completed     map[int64]bool // versions whose rollout completed
	finished      int
	succeeded     int
	trace         []string
}

type assignMsg struct {
	agent string
	a     assignment
}

type Stats struct {
	Steps, Rollouts, Completed int
}

// Run plays one history and returns the first broken rule, if any.
func Run(seed uint64, steps int, m Mutant) (Stats, error) {
	w := newWorld(seed, m)
	for i := range steps {
		w.act()
		if err := w.check(); err != nil {
			return Stats{i + 1, w.finished, w.succeeded}, w.fail(seed, i, err)
		}
	}
	n, err := w.settle()
	if err != nil {
		return Stats{steps + n, w.finished, w.succeeded}, w.fail(seed, steps+n, err)
	}
	return Stats{steps + n, w.finished, w.succeeded}, nil
}

func (w *world) fail(seed uint64, step int, err error) error {
	tail := w.trace[max(0, len(w.trace)-12):]
	return fmt.Errorf("seed %d, step %d: %w\nlast events: %v", seed, step, err, tail)
}

func newWorld(seed uint64, m Mutant) *world {
	w := &world{
		rng: rand.New(rand.NewPCG(seed, 0x7469646567617465)), mutant: m,
		now:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		agents: map[string]*agent{}, assign: map[string]assignment{},
		stable: 1, nextVer: 2, bad: map[int64]string{}, quarant: map[int64]bool{},
		wavesReleased: map[string]int{}, lastVerdict: map[int64]rollout.VerdictResult{},
		completed: map[int64]bool{1: true},
	}
	w.chaos = w.rng.Float64()
	for s := range 1 + w.rng.IntN(3) {
		for range 1 + w.rng.IntN(8) {
			w.join(fmt.Sprintf("s%d", s))
		}
	}
	return w
}

func (w *world) logf(format string, a ...any) { w.trace = append(w.trace, fmt.Sprintf(format, a...)) }

func (w *world) join(stratum string) {
	id := fmt.Sprintf("i%d", len(w.agents))
	w.agents[id] = &agent{id: id, stratum: stratum, up: true, running: w.stable, refused: map[int64]int64{}}
	w.order = append(w.order, id)
	v, rid := w.stable, int64(0)
	if w.mutant == JoinersGetNew && w.active != nil {
		v, rid = w.active.to, w.active.r.ID
	}
	w.setAssign(id, v, rid)
}

func (w *world) setAssign(id string, version, rolloutID int64) {
	a := assignment{version, w.assign[id].generation + 1, rolloutID}
	w.assign[id] = a
	w.toAgent = append(w.toAgent, assignMsg{id, a})
}

var cfg = rollout.Config{DispatchTimeout: 20 * time.Second, LostAfter: 15 * time.Second}

func (w *world) fault() bool { return w.rng.Float64() < w.chaos }

// act performs one random event.
func (w *world) act() {
	w.now = w.now.Add(time.Duration(w.rng.IntN(100+int(1500*w.chaos))) * time.Millisecond)
	switch p := w.rng.IntN(100); {
	case p < 5:
		w.publish()
	case p < 8 && len(w.agents) < 40:
		w.join(fmt.Sprintf("s%d", w.rng.IntN(3)))
	case p < 12 && w.fault(): // an agent crashes or comes back
		a := w.agents[w.order[w.rng.IntN(len(w.order))]]
		if a.up {
			a.up = false
		} else {
			w.reconnect(a)
		}
	case p < 14 && w.fault():
		w.human()
	case p < 26:
		w.read(w.rng.IntN(2))
	case p < 50:
		w.replicaStep(w.rng.IntN(2))
	case p < 76:
		w.deliverToAgent()
	default:
		w.deliverToServer()
	}
}

func (w *world) publish() {
	v := w.nextVer
	if w.rng.IntN(6) == 0 && w.nextVer > 2 { // someone publishes an old version again
		v = 1 + w.rng.Int64N(w.nextVer-1)
	} else {
		w.nextVer++
		if w.rng.IntN(3) == 0 {
			w.bad[v] = fmt.Sprintf("s%d", w.rng.IntN(3))
		}
	}
	if w.frozen || v == w.stable || (w.quarant[v] && w.mutant != NoQuarantine) || (w.active != nil && w.active.to == v) {
		return
	}
	w.pending = v
}

func (w *world) read(replica int) {
	if w.active == nil {
		w.stale[replica] = nil
		w.startPending()
		return
	}
	s := *w.active
	s.targets = slices.Clone(w.active.targets)
	for i, t := range s.targets {
		if w.agents[t.InstanceID].up {
			s.targets[i].LastSeen = w.now
			w.active.targets[i].LastSeen = w.now
		}
	}
	w.stale[replica] = &s
}

func (w *world) startPending() {
	v := w.pending
	if v == 0 || w.frozen {
		return
	}
	w.pending = 0
	if v == w.stable || (w.quarant[v] && w.mutant != NoQuarantine) {
		return
	}
	w.nextID++
	cands := make([]rollout.Candidate, 0, len(w.order))
	for _, id := range w.order {
		if !w.agents[id].up {
			continue
		}
		s := w.agents[id].stratum
		if w.mutant == NoStrata {
			s = "all"
		}
		cands = append(cands, rollout.Candidate{InstanceID: id, Stratum: s})
	}
	waves, n := rollout.PlanWaves(w.nextID, cands, rollout.Profiles["medium"].Percents)
	snap := &snapshot{from: w.stable, to: v}
	for _, c := range cands {
		snap.targets = append(snap.targets, rollout.Target{InstanceID: c.InstanceID, Stratum: w.agents[c.InstanceID].stratum,
			Wave: waves[c.InstanceID], Status: rollout.Waiting, LastSeen: w.now})
	}
	snap.r = rollout.Rollout{ID: w.nextID, State: rollout.Running, Waves: n, Bake: 5 * time.Second, Machine: w.rng.IntN(2) == 0}
	w.active = snap
	w.logf("start r%d v%d->v%d waves=%d", w.nextID, w.stable, v, n)
	w.apply(snap, rollout.Start(snap.r, snap.targets, w.now))
}

// verdict stands in for the judge: right most of the time, blind sometimes,
// and wrong sometimes.
func (w *world) verdict(s *snapshot) *rollout.Verdict {
	broken := false
	for _, t := range s.targets {
		if t.Status == rollout.Applied && w.bad[s.to] == t.Stratum && w.bad[s.to] != "" {
			broken = true
		}
	}
	res := rollout.Pass
	noise := 20
	if w.fault() {
		noise = w.rng.IntN(20)
	}
	switch p := noise; {
	case p < 3:
		res = rollout.Inconclusive
	case p == 3:
		res = rollout.Fail
	case p == 4:
		res = rollout.SharedDamage
	case broken:
		res = rollout.Fail
	}
	w.lastVerdict[s.r.ID] = res
	if res == rollout.Inconclusive && w.mutant == GuessWhenBlind {
		return &rollout.Verdict{Result: rollout.Pass}
	}
	return &rollout.Verdict{Result: res, Reason: "simulated"}
}

func (w *world) replicaStep(replica int) {
	s := w.stale[replica]
	if s == nil {
		return
	}
	in := rollout.Input{Now: w.now, Rollout: s.r, Targets: s.targets, Config: cfg, TrustSilence: w.rng.IntN(4) > 0}
	if s.r.Phase == rollout.Baking || s.r.Phase == rollout.Judging {
		in.Verdict = w.verdict(s)
	}
	known := map[string]bool{}
	for _, t := range s.targets {
		known[t.InstanceID] = true
	}
	for _, id := range w.order {
		if !known[id] {
			in.Joiners = append(in.Joiners, rollout.Target{InstanceID: id, Stratum: w.agents[id].stratum, LastSeen: w.now})
		}
	}
	w.apply(s, rollout.Step(in))
}

func (w *world) human() {
	s := w.active
	if s == nil {
		if w.frozen && w.rng.IntN(3) == 0 {
			w.frozen, w.history = false, ""
		}
		return
	}
	a := []rollout.Action{rollout.Pause, rollout.Resume, rollout.Resume, rollout.Resume, rollout.Abort}[w.rng.IntN(5)]
	if d, err := rollout.Human(a, s.r, s.targets, w.now, "simulated"); err == nil {
		w.apply(s, d)
	}
}

// apply is the store's transaction.
func (w *world) apply(read *snapshot, d rollout.Decision) {
	if !d.Changed() || w.active == nil || w.active.r.ID != read.r.ID {
		return
	}
	cur := w.active
	if cur.r.StateVersion != read.r.StateVersion && w.mutant != NoCompareAndSet {
		return
	}
	version := cur.r.StateVersion
	cur.r = d.Next
	cur.r.StateVersion = version + 1
	w.logf("r%d %s wave=%d", cur.r.ID, d.Kind, cur.r.CurrentWave)

	cur.targets = append(cur.targets, d.AddTargets...)
	status := func(ids []string, from []rollout.TargetStatus, to rollout.TargetStatus) {
		for i := range cur.targets {
			if slices.Contains(ids, cur.targets[i].InstanceID) && slices.Contains(from, cur.targets[i].Status) {
				cur.targets[i].Status = to
			}
		}
	}
	if d.Kind == "wave_released" {
		w.wavesReleased[fmt.Sprintf("%d/%d", cur.r.ID, cur.r.CurrentWave)]++
		if cur.r.CurrentWave > 1 && w.lastVerdict[cur.r.ID] != rollout.Pass {
			w.wavesReleased["blind"]++
		}
		if w.mutant == EagerStable {
			w.stable = cur.to
		}
	}
	status(d.Release, []rollout.TargetStatus{rollout.Waiting}, rollout.Assigned)
	for _, id := range d.Release {
		w.setAssign(id, cur.to, cur.r.ID)
	}
	status(d.MarkLost, []rollout.TargetStatus{rollout.Assigned, rollout.Applied}, rollout.Lost)
	for _, id := range d.Restore {
		w.setAssign(id, cur.from, cur.r.ID)
	}
	if d.Quarantine {
		w.quarant[cur.to] = true
	}
	if d.SetStable {
		w.stable = cur.to
		w.completed[cur.to] = true
		w.succeeded++
		if w.lastVerdict[cur.r.ID] != rollout.Pass && cur.r.Waves > 0 {
			w.wavesReleased["blind"]++
		}
		for _, id := range w.order {
			if w.assign[id].version != cur.to {
				w.setAssign(id, cur.to, 0)
			}
		}
	}
	var trip bool
	w.history, trip = rollout.RecordOutcome(w.history, d.Outcome)
	if trip && cur.r.Machine {
		w.frozen, w.pending = true, 0
	}
	if cur.r.State.Terminal() {
		w.active = nil
		w.finished++
	}
}

func (w *world) deliverToAgent() {
	if len(w.toAgent) == 0 {
		return
	}
	i := w.rng.IntN(len(w.toAgent)) // reordering
	m := w.toAgent[i]
	if w.rng.IntN(8) > 0 { // otherwise it is delivered again later
		w.toAgent = slices.Delete(w.toAgent, i, i+1)
	}
	if a := w.agents[m.agent]; a.up {
		w.receive(a, m.a)
	}
}

func (w *world) receive(a *agent, m assignment) {
	if m.generation < a.generation && w.mutant != NoGenerations {
		return
	}
	if m.generation == a.generation && a.last != nil {
		w.toServer = append(w.toServer, *a.last)
		return
	}
	a.generation = m.generation
	rep := report{agent: a.id, version: m.version, generation: m.generation}
	refusedIn, refused := a.refused[m.version]
	switch {
	case refused && refusedIn == m.rollout && m.version != a.running:
		rep.reverted = true
	case w.bad[m.version] == a.stratum && w.bad[m.version] != "" && w.rng.IntN(4) > 0 && !w.completed[m.version]:
		// The local trial fails, so the agent stays on what it had.
		a.refused[m.version] = m.rollout
		rep.reverted = true
	default:
		a.running = m.version
	}
	a.last = &rep
	w.toServer = append(w.toServer, rep)
}

func (w *world) reconnect(a *agent) {
	a.up = true
	if w.mutant == DropOnDisconnect {
		return
	}
	w.toAgent = append(w.toAgent, assignMsg{a.id, w.assign[a.id]})
}

func (w *world) deliverToServer() {
	if len(w.toServer) == 0 {
		return
	}
	i := w.rng.IntN(len(w.toServer))
	m := w.toServer[i]
	switch w.rng.IntN(10) {
	case 0: // delivered twice
	case 1: // lost with its connection: the agent drops and reconnects
		w.toServer = slices.Delete(w.toServer, i, i+1)
		w.reconnect(w.agents[m.agent])
		return
	default:
		w.toServer = slices.Delete(w.toServer, i, i+1)
	}
	w.record(m)
}

// record mirrors store.RecordReport.
func (w *world) record(m report) {
	s := w.active
	if s == nil {
		return
	}
	for i := range s.targets {
		t := &s.targets[i]
		if t.InstanceID != m.agent {
			continue
		}
		t.LastSeen = w.now
		switch {
		case m.version == s.to && s.r.State == rollout.RollingBack:
			return
		case m.version == s.to && m.reverted:
			if t.Status == rollout.Assigned || t.Status == rollout.Applied || t.Status == rollout.Lost {
				t.Status = rollout.Reverted
				w.setAssign(m.agent, s.from, s.r.ID)
			}
		case m.version == s.to:
			if t.Status == rollout.Assigned || t.Status == rollout.Lost {
				t.Status = rollout.Applied
			}
		case m.version == s.from && s.r.State == rollout.RollingBack && m.generation == w.assign[m.agent].generation:
			if t.Status != rollout.Waiting {
				t.Status = rollout.TargetRolledB
			}
		}
	}
}

// check verifies the safety rules of the design after every single event.
func (w *world) check() error {
	if n := w.wavesReleased["blind"]; n > 0 {
		return fmt.Errorf("rule 5: a rollout advanced without a PASS")
	}
	for k, n := range w.wavesReleased {
		if n > 1 {
			return fmt.Errorf("rule 7: wave %s was released %d times", k, n)
		}
	}
	if !w.completed[w.stable] {
		return fmt.Errorf("rule 3: stable moved to v%d, which never completed", w.stable)
	}
	if s := w.active; s != nil {
		if w.quarant[s.to] && s.r.State == rollout.Running {
			return fmt.Errorf("rule 4: quarantined v%d is rolling out", s.to)
		}
		released, first := map[string]bool{}, map[string]bool{}
		for _, t := range s.targets {
			if t.Released() {
				released[t.InstanceID] = true
				if t.Wave > s.r.CurrentWave {
					return fmt.Errorf("rule 2: %s of wave %d is released in wave %d", t.InstanceID, t.Wave, s.r.CurrentWave)
				}
			}
			if t.Wave == 1 {
				first[t.Stratum] = true
			}
		}
		// Checked in wave 1 only: a server of a brand-new stratum can join later.
		// It gets the version in the last wave, where the judge has no baseline
		// for it and therefore pauses.
		for _, t := range s.targets {
			if s.r.CurrentWave == 1 && !first[t.Stratum] {
				return fmt.Errorf("wave 1 does not cover stratum %s", t.Stratum)
			}
		}
		if !w.completed[s.to] { // an old version may legitimately still run somewhere
			for _, id := range w.order {
				if w.agents[id].running == s.to && !released[id] {
					return fmt.Errorf("rule 2: %s runs v%d outside the released waves", id, s.to)
				}
			}
		}
	}
	for _, id := range w.order {
		a := w.agents[id]
		if a.generation == w.assign[id].generation && a.running != w.assign[id].version && a.refused[w.assign[id].version] == 0 &&
			(a.last == nil || !a.last.reverted) {
			return fmt.Errorf("%s holds generation %d but runs v%d, not v%d", id, a.generation, a.running, w.assign[id].version)
		}
	}
	return nil
}

// settle stops all faults and checks that the system finishes what it started:
// the rollout ends and every server runs the stable version.
func (w *world) settle() (int, error) {
	w.pending = 0
	for _, id := range w.order {
		if !w.agents[id].up {
			w.reconnect(w.agents[id])
		}
	}
	n := 0
	for ; n < 5000; n++ {
		w.now = w.now.Add(500 * time.Millisecond)
		for len(w.toAgent) > 0 {
			m := w.toAgent[0]
			w.toAgent = w.toAgent[1:]
			w.receive(w.agents[m.agent], m.a)
		}
		for len(w.toServer) > 0 {
			m := w.toServer[0]
			w.toServer = w.toServer[1:]
			w.record(m)
		}
		if w.active == nil && len(w.toAgent) == 0 {
			break
		}
		if w.active != nil {
			if w.active.r.State == rollout.Paused {
				d, _ := rollout.Human(rollout.Resume, w.active.r, w.active.targets, w.now, "")
				w.apply(w.active, d)
			}
			w.read(0)
			w.replicaStep(0)
		}
		if err := w.check(); err != nil {
			return n, err
		}
	}
	if w.active != nil {
		return n, fmt.Errorf("liveness: r%d is stuck in %s/%s", w.active.r.ID, w.active.r.State, w.active.r.Phase)
	}
	for _, id := range w.order {
		if a := w.agents[id]; a.running != w.stable && !w.failedHere(a) {
			return n, fmt.Errorf("convergence: %s runs v%d, stable is v%d", id, a.running, w.stable)
		}
	}
	return n, nil
}

// failedHere: a server whose own trial refused the stable version stays on its
// last known good and says so.
func (w *world) failedHere(a *agent) bool {
	return a.last != nil && a.last.reverted && a.last.version == w.stable
}
