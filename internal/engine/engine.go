// Package engine drives rollouts: it reads snapshots from the store, asks the
// pure packages what to do, and writes the answer back.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"tidegate/internal/blob"
	"tidegate/internal/guard"
	"tidegate/internal/judge"
	"tidegate/internal/review"
	"tidegate/internal/risk"
	"tidegate/internal/rollout"
	"tidegate/internal/store"
)

const leaseName = "rollout-driver"

var (
	transitions = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "tidegate_transitions_total", Help: "Rollout transitions written, by kind."}, []string{"kind"})
	staleWrites = promauto.NewCounter(prometheus.CounterOpts{
		Name: "tidegate_stale_writes_total", Help: "Transitions refused because another replica was faster."})
	verdicts = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "tidegate_verdicts_total", Help: "Health judge results."}, []string{"result"})
	leading = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "tidegate_leader", Help: "1 while this replica holds the rollout lease."})
)

type Config struct {
	Name            string
	TimeScale       float64       // multiplies bake times and the evaluation interval
	EvalInterval    time.Duration // before scaling
	DispatchTimeout time.Duration
	LostAfter       time.Duration
	LeaseTTL        time.Duration
	Tick            time.Duration
	// GuardsOff and StrataOff exist for the outage replays, which measure what
	// each layer contributes. Both are loud in the logs.
	GuardsOff bool
	StrataOff bool
}

func DefaultConfig(name string) Config {
	return Config{Name: name, TimeScale: 1, EvalInterval: 15 * time.Second, DispatchTimeout: time.Minute,
		LostAfter: 20 * time.Second, LeaseTTL: 5 * time.Second, Tick: 500 * time.Millisecond}
}

func (c Config) scaled(d time.Duration) time.Duration {
	return time.Duration(float64(d) * c.TimeScale)
}

type Engine struct {
	cfg      Config
	store    *store.Store
	blobs    blob.Store
	metrics  judge.Querier
	reviewer review.Reviewer // nil when off
	log      *slog.Logger
	wake     chan struct{}

	mu       sync.Mutex
	busy     map[int64]bool
	lastEval map[int64]time.Time
	// steadySince is when this replica began an unbroken run of successful
	// ticks as leader. Until it is older than LostAfter, a silent instance may
	// just mean that we were the ones who were down.
	steadySince time.Time
}

func New(cfg Config, st *store.Store, blobs blob.Store, q judge.Querier, rv review.Reviewer, log *slog.Logger) *Engine {
	return &Engine{cfg: cfg, store: st, blobs: blobs, metrics: q, reviewer: rv, log: log,
		wake: make(chan struct{}, 1), busy: map[int64]bool{}, lastEval: map[int64]time.Time{}}
}

// Wake asks for a tick soon.
func (e *Engine) Wake() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *Engine) Run(ctx context.Context) {
	defer func() {
		// Hand over right away on a clean shutdown.
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = e.store.ReleaseLease(c, leaseName, e.cfg.Name)
	}()
	var wg sync.WaitGroup
	defer wg.Wait()
	tick := time.NewTicker(e.cfg.Tick)
	defer tick.Stop()
	var renewed time.Time
	leader := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-e.wake:
		}
		if now := time.Now(); !leader || now.Sub(renewed) > e.cfg.LeaseTTL/3 {
			got, err := e.store.AcquireLease(ctx, leaseName, e.cfg.Name, e.cfg.LeaseTTL)
			if err != nil {
				e.trouble("lease", err)
				leader = false
				continue
			}
			if got != leader {
				e.log.Info("lease", "leading", got)
				e.unsteady()
			}
			leader, renewed = got, now
		}
		if !leader {
			leading.Set(0)
			continue
		}
		leading.Set(1)
		if err := e.tick(ctx, &wg); err != nil {
			e.trouble("tick", err)
			continue
		}
		e.steady()
	}
}

func (e *Engine) steady() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.steadySince.IsZero() {
		e.steadySince = time.Now()
	}
}

func (e *Engine) unsteady() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.steadySince = time.Time{}
}

func (e *Engine) trouble(what string, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	e.unsteady()
	e.log.Error(what, "err", err)
}

func (e *Engine) trustSilence() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return !e.steadySince.IsZero() && time.Since(e.steadySince) > e.cfg.LostAfter
}

// tick starts one goroutine per rollout that has work, so that a slow review
// or query for one key cannot hold up the others.
func (e *Engine) tick(ctx context.Context, wg *sync.WaitGroup) error {
	active, startable, err := e.store.Work(ctx)
	if err != nil {
		return err
	}
	run := func(id int64, f func(context.Context, int64) error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.busy[id] {
			return
		}
		e.busy[id] = true
		wg.Go(func() {
			err := f(ctx, id)
			e.mu.Lock()
			delete(e.busy, id)
			e.mu.Unlock()
			if errors.Is(err, store.ErrStale) {
				staleWrites.Inc()
			} else if err != nil {
				e.trouble(fmt.Sprintf("rollout %d", id), err)
			}
		})
	}
	for _, id := range active {
		run(id, e.advance)
	}
	for _, id := range startable {
		run(id, e.store.BeginValidation)
	}
	return nil
}

func (e *Engine) advance(ctx context.Context, id int64) error {
	r, err := e.store.LoadRollout(ctx, id)
	if err != nil {
		return err
	}
	if r.State == rollout.Validating {
		return e.validate(ctx, r)
	}
	in := rollout.Input{Now: r.Now, Rollout: r.Rollout, Targets: r.Targets, Joiners: r.Joiners, TrustSilence: e.trustSilence(),
		Config: rollout.Config{DispatchTimeout: e.cfg.DispatchTimeout, LostAfter: e.cfg.LostAfter}}
	data := map[string]any{}
	if r.State == rollout.Running && e.evalDue(r) {
		v, checks := judge.Evaluate(ctx, e.metrics, judge.Input{Checks: r.Def.Checks, Targets: r.Targets,
			Now: r.Now, BakeStarted: r.PhaseStarted, RolloutStarted: started(r)})
		in.Verdict = &v
		verdicts.WithLabelValues(string(v.Result)).Inc()
		data["verdict"], data["checks"] = v.Result, checks
		if err := e.store.AddEvaluation(ctx, r, e.cfg.Name, v, checks); err != nil {
			return err
		}
	}
	d := rollout.Step(in)
	if !d.Changed() {
		return nil
	}
	return e.apply(ctx, r, store.Transition{Decision: d, Actor: e.cfg.Name, Data: data})
}

func started(r *store.Rollout) time.Time {
	if r.StartedAt != nil {
		return *r.StartedAt
	}
	return r.CreatedAt
}

// evalDue spaces evaluations out. Looking more often would raise the chance
// of a false alarm without adding much information.
func (e *Engine) evalDue(r *store.Rollout) bool {
	if r.Phase != rollout.Baking && r.Phase != rollout.Judging {
		return false
	}
	interval := max(e.cfg.scaled(e.cfg.EvalInterval), time.Second)
	e.mu.Lock()
	defer e.mu.Unlock()
	last := e.lastEval[r.ID]
	// The final look at the end of a bake happens at once, unless it has to
	// confirm an earlier failing one.
	due := r.Now.Sub(last) >= interval && r.Now.Sub(r.PhaseStarted) >= interval ||
		r.Phase == rollout.Judging && r.FailStreak == 0
	if due {
		e.lastEval[r.ID] = r.Now
	}
	return due
}

func (e *Engine) apply(ctx context.Context, r *store.Rollout, t store.Transition) error {
	if err := e.store.Apply(ctx, r, t); err != nil {
		return err
	}
	transitions.WithLabelValues(t.Kind).Inc()
	e.log.Info("rollout", "id", r.ID, "key", r.Def.Key, "kind", t.Kind, "wave", t.Next.CurrentWave, "waves", t.Next.Waves, "reason", t.Next.Reason)
	if t.Next.State.Terminal() {
		e.mu.Lock()
		delete(e.lastEval, r.ID)
		e.mu.Unlock()
	}
	e.Wake()
	return nil
}

// validate runs the guards, scores the change and picks a profile.
func (e *Engine) validate(ctx context.Context, r *store.Rollout) error {
	content, err := e.blobs.Get(ctx, r.ToDigest)
	if err != nil {
		return fmt.Errorf("read new version: %w", err)
	}
	stable, err := e.blobs.Get(ctx, r.FromDigest)
	if err != nil {
		return fmt.Errorf("read stable version: %w", err)
	}
	t := store.Transition{Actor: e.cfg.Name, ChangeSize: guard.ChangeSize(stable, content)}
	next := r.Rollout
	if e.cfg.GuardsOff {
		e.log.Warn("guards are switched off", "rollout", r.ID)
	} else if err := guard.Check(r.Def, content, stable); err != nil {
		next.State, next.Reason = rollout.Rejected, err.Error()
		t.Decision = rollout.Decision{Next: next, Kind: "rejected", Outcome: rollout.Failure}
		return e.apply(ctx, r, t)
	}

	hist, err := e.store.ChangeHistory(ctx, r)
	if err != nil {
		return err
	}
	sig := risk.Signals{FleetShare: hist.FleetShare, ChangeSize: t.ChangeSize, PastChangeSizes: hist.PastSizes,
		RecentRollbacks: hist.RecentRollbacks, HasSchema: r.Def.Guards.SchemaInline != "", HasChecks: len(r.Def.Checks) > 0,
		DaysSinceChanged: hist.DaysSinceChanged}
	for _, c := range r.Def.Consumers {
		sig.ConsumerTiers = append(sig.ConsumerTiers, c.Tier)
	}
	a := risk.Default.Score(sig)
	if e.reviewer != nil {
		incidents, err := e.store.RecentIncidents(ctx, r.KeyID)
		if err != nil {
			return err
		}
		a = review.Apply(ctx, e.reviewer, risk.Default, a, review.Request{Def: r.Def, Stable: stable, Content: content, RecentIncidents: incidents})
	}
	name := a.Profile
	if r.Def.Plan.Profile != "auto" {
		name = risk.Stricter(r.Def.Plan.Profile, a.Profile) // a fixed profile is a floor
	}
	if r.EmergencyReason != "" {
		name = "emergency"
	}
	p := rollout.Profiles[name]
	next.Bake = e.cfg.scaled(p.Bake)
	t.Risk, t.Profile = &a, name
	t.Data = map[string]any{"profile": name, "score": a.Score}
	if p.NeedsApproval {
		next.State = rollout.AwaitingApproval
		t.Decision = rollout.Decision{Next: next, Kind: "awaiting_approval"}
		return e.apply(ctx, r, t)
	}
	r.Profile = name
	planned, waves, err := e.plan(ctx, r)
	if err != nil {
		return err
	}
	next.Waves, t.Plan = waves, planned
	t.Decision = rollout.Start(next, planned, r.Now)
	return e.apply(ctx, r, t)
}

// plan fixes the target list and the waves.
func (e *Engine) plan(ctx context.Context, r *store.Rollout) ([]rollout.Target, int, error) {
	targets, err := e.store.Candidates(ctx, r)
	if err != nil {
		return nil, 0, err
	}
	if e.cfg.StrataOff {
		e.log.Warn("strata are switched off", "rollout", r.ID)
		for i := range targets {
			targets[i].Stratum = "all"
		}
	}
	cands := make([]rollout.Candidate, len(targets))
	for i, t := range targets {
		cands[i] = rollout.Candidate{InstanceID: t.InstanceID, Stratum: t.Stratum}
	}
	waves, n := rollout.PlanWaves(r.ID, cands, rollout.Profiles[r.Profile].Percents)
	for i := range targets {
		targets[i].Wave = waves[targets[i].InstanceID]
	}
	return targets, n, nil
}

var ErrOwnChange = errors.New("the publisher cannot approve their own change")

// Act applies a person's decision. It works on every replica: a losing race
// with the driver is retried on fresh state.
func (e *Engine) Act(ctx context.Context, id int64, a rollout.Action, actor, reason string) (rollout.State, error) {
	for attempt := 0; ; attempt++ {
		r, err := e.store.LoadRollout(ctx, id)
		if err != nil {
			return "", err
		}
		if a == rollout.Approve && r.PublishedBy == actor {
			return "", ErrOwnChange
		}
		t := store.Transition{Actor: actor, Data: map[string]any{"action": a, "note": reason}}
		if a == rollout.Approve && r.State == rollout.AwaitingApproval {
			if t.Plan, r.Waves, err = e.plan(ctx, r); err != nil {
				return "", err
			}
			r.Targets = t.Plan
		}
		if t.Decision, err = rollout.Human(a, r.Rollout, r.Targets, r.Now, reason); err != nil {
			return "", fmt.Errorf("%w: %w", store.ErrConflict, err)
		}
		err = e.apply(ctx, r, t)
		if errors.Is(err, store.ErrStale) && attempt < 5 {
			continue
		}
		return t.Next.State, err
	}
}
