package store_test

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tidegate/internal/keydef"
	"tidegate/internal/rollout"
	"tidegate/internal/store"
	"tidegate/internal/store/storetest"
)

func open(t *testing.T) *store.Store {
	s, ctx := storetest.Open(t), t.Context()
	// Replicas may start together.
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if err := s.Migrate(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	return s
}

const env, key = "prod", "edge/a"

func setup(t *testing.T, s *store.Store, source string, instances int) {
	ctx := t.Context()
	def := &keydef.Definition{Key: key, Env: env, Format: "text", Source: source, Selector: map[string]string{"role": "edge"}}
	must(t, s.PutKey(ctx, def, "alice"))
	for i := range instances {
		must(t, s.RegisterInstance(ctx, env, fmt.Sprintf("i%d", i), map[string]string{"role": "edge"}))
	}
	if o, _ := publish(t, s, "v1"); o != store.NeedsFirstVersion {
		t.Fatalf("first publish: %v", o)
	}
	must(t, s.SetFirstVersion(ctx, env, key, "v1", "alice"))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func publish(t *testing.T, s *store.Store, digest string) (store.PublishOutcome, int64) {
	t.Helper()
	o, id, err := s.Publish(t.Context(), store.NewVersion{Env: env, Key: key, Digest: digest, Signature: []byte("s"), By: "ci"})
	must(t, err)
	return o, id
}

// begin validates and starts a rollout with everyone in wave 1 or 2.
func begin(t *testing.T, s *store.Store, id int64) *store.Rollout {
	t.Helper()
	ctx := t.Context()
	must(t, s.BeginValidation(ctx, id))
	r, err := s.LoadRollout(ctx, id)
	must(t, err)
	plan, err := s.Candidates(ctx, r)
	must(t, err)
	next := r.Rollout
	next.Waves = 2
	for i := range plan {
		plan[i].Wave = min(i+1, 2)
	}
	must(t, s.Apply(ctx, r, store.Transition{Decision: rollout.Start(next, plan, r.Now), Plan: plan, Actor: "test"}))
	r, err = s.LoadRollout(ctx, id)
	must(t, err)
	return r
}

func desired(t *testing.T, s *store.Store, instance string) store.Desired {
	t.Helper()
	d, err := s.DesiredFor(t.Context(), []string{instance}, 0)
	must(t, err)
	if len(d) != 1 {
		t.Fatalf("%s has %d assignments", instance, len(d))
	}
	return d[0]
}

func TestOnlyOneReplicaWinsATransition(t *testing.T) {
	s := open(t)
	setup(t, s, "human", 3)
	_, id := publish(t, s, "v2")
	r := begin(t, s, id)
	var won, stale atomic.Int32
	var wg sync.WaitGroup
	for range 20 { // twenty replicas read the same snapshot and all act on it
		wg.Go(func() {
			d, err := rollout.Human(rollout.Pause, r.Rollout, r.Targets, r.Now, "race")
			if err != nil {
				t.Error(err)
			}
			switch err := s.Apply(t.Context(), r, store.Transition{Decision: d, Actor: "x"}); {
			case err == nil:
				won.Add(1)
			case errors.Is(err, store.ErrStale):
				stale.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 || stale.Load() != 19 {
		t.Fatalf("%d won, %d were refused", won.Load(), stale.Load())
	}
}

func TestOneActiveRolloutAndNewestWaits(t *testing.T) {
	s := open(t)
	setup(t, s, "machine", 3)
	_, first := publish(t, s, "v2")
	begin(t, s, first)
	_, second := publish(t, s, "v3")
	_, third := publish(t, s, "v4")
	if err := s.BeginValidation(t.Context(), third); !errors.Is(err, store.ErrStale) {
		t.Fatalf("a second rollout of the same key started: %v", err)
	}
	r, err := s.LoadRollout(t.Context(), second)
	must(t, err)
	if r.State != rollout.Superseded {
		t.Fatalf("older waiting version is %s", r.State)
	}
	if o, _ := publish(t, s, "v2"); o != store.Unchanged {
		t.Fatalf("publishing the version that is rolling out: %v", o)
	}
}

func TestRollbackQuarantinesAndFreezes(t *testing.T) {
	s := open(t)
	setup(t, s, "machine", 3)
	ctx := t.Context()
	for i, v := range []string{"bad1", "bad2"} {
		_, id := publish(t, s, v)
		r := begin(t, s, id)
		first := r.Targets[0].InstanceID
		d := desired(t, s, first)
		if d.Digest != v || d.RolloutID != id {
			t.Fatalf("wave 1 has %+v", d)
		}
		if other := desired(t, s, r.Targets[1].InstanceID); other.Digest != "v1" {
			t.Fatalf("an instance outside wave 1 got %s", other.Digest)
		}
		must(t, s.RecordReport(ctx, store.Report{Env: env, InstanceID: first, Key: key, Digest: v, Generation: d.Generation, Reverted: true, Reason: "crash"}))
		if back := desired(t, s, first); back.Digest != "v1" || back.Generation <= d.Generation {
			t.Fatalf("still assigned to the version it refused: %+v", back)
		}
		r, err := s.LoadRollout(ctx, id)
		must(t, err)
		dec := rollout.Step(rollout.Input{Now: r.Now, Rollout: r.Rollout, Targets: r.Targets})
		if dec.Kind != "rolling_back" {
			t.Fatalf("got %q", dec.Kind)
		}
		must(t, s.Apply(ctx, r, store.Transition{Decision: dec, Actor: "x"}))
		r, _ = s.LoadRollout(ctx, id)
		must(t, s.Apply(ctx, r, store.Transition{Decision: rollout.Step(rollout.Input{Now: r.Now, Rollout: r.Rollout, Targets: r.Targets}), Actor: "x"}))
		k, _ := s.GetKey(ctx, env, key)
		if frozen := k.FrozenReason != ""; frozen != (i == 1) {
			t.Fatalf("after %d failures frozen=%v", i+1, frozen)
		}
		if k.StableDigest != "v1" {
			t.Fatal("stable moved")
		}
	}
	if o, _ := publish(t, s, "bad1"); o != store.Quarantined {
		t.Fatalf("a rolled back digest was accepted: %v", o)
	}
	if o, _ := publish(t, s, "good"); o != store.KeyFrozen {
		t.Fatalf("a frozen key accepted a rollout: %v", o)
	}
	must(t, s.Unfreeze(ctx, env, key, "fixed", "alice"))
	if o, _ := publish(t, s, "good"); o != store.Queued {
		t.Fatalf("unfrozen key: %v", o)
	}
}

func TestLateAndRepeatedReportsAreHarmless(t *testing.T) {
	s := open(t)
	setup(t, s, "human", 2)
	ctx := t.Context()
	_, id := publish(t, s, "v2")
	r := begin(t, s, id)
	inst := r.Targets[0].InstanceID
	rep := store.Report{Env: env, InstanceID: inst, Key: key, Digest: "v2", Reverted: true}
	must(t, s.RecordReport(ctx, rep))
	gen := desired(t, s, inst).Generation
	must(t, s.RecordReport(ctx, rep)) // twice
	rep.Reverted = false
	must(t, s.RecordReport(ctx, rep)) // an old APPLIED arrives after the revert
	r, _ = s.LoadRollout(ctx, id)
	if r.Targets[0].Status != rollout.Reverted || desired(t, s, inst).Generation != gen {
		t.Fatalf("status %s", r.Targets[0].Status)
	}
	rep.InstanceID = r.Targets[1].InstanceID // not released yet
	must(t, s.RecordReport(ctx, rep))
	r, _ = s.LoadRollout(ctx, id)
	if r.Targets[1].Status != rollout.Waiting {
		t.Fatal("a report released an instance")
	}
}

func TestInstanceJoiningDuringRolloutGetsStable(t *testing.T) {
	s := open(t)
	setup(t, s, "human", 2)
	_, id := publish(t, s, "v2")
	begin(t, s, id)
	must(t, s.RegisterInstance(t.Context(), env, "late", map[string]string{"role": "edge"}))
	if d := desired(t, s, "late"); d.Digest != "v1" {
		t.Fatalf("late instance got %s", d.Digest)
	}
	r, err := s.LoadRollout(t.Context(), id)
	must(t, err)
	if len(r.Joiners) != 1 || r.Joiners[0].InstanceID != "late" {
		t.Fatalf("joiners: %+v", r.Joiners)
	}
}

// Completion moves the stable pointer while new instances register. None may
// end up on the old version.
func TestRegisterRacesWithCompletion(t *testing.T) {
	s := open(t)
	setup(t, s, "human", 1)
	ctx := t.Context()
	_, id := publish(t, s, "v2")
	r := begin(t, s, id)
	next := r.Rollout
	next.State = rollout.Completed
	var wg sync.WaitGroup
	for i := range 30 {
		wg.Go(func() {
			if err := s.RegisterInstance(ctx, env, fmt.Sprintf("n%d", i), map[string]string{"role": "edge"}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Go(func() {
		if err := s.Apply(ctx, r, store.Transition{Decision: rollout.Decision{Next: next, Kind: "completed", SetStable: true, Outcome: rollout.Success}, Actor: "x"}); err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	for i := range 30 {
		if d := desired(t, s, fmt.Sprintf("n%d", i)); d.Digest != "v2" {
			t.Fatalf("n%d is stuck on %s", i, d.Digest)
		}
	}
}

func TestLease(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	take := func(who string, ttl time.Duration) bool {
		ok, err := s.AcquireLease(ctx, "l", who, ttl)
		must(t, err)
		return ok
	}
	if !take("a", time.Minute) || take("b", time.Minute) || !take("a", time.Millisecond) {
		t.Fatal("lease rules are broken")
	}
	time.Sleep(20 * time.Millisecond) // database clock, cannot be faked
	if !take("b", time.Minute) || take("a", time.Minute) {
		t.Fatal("an expired lease was not taken over")
	}
}

func TestKeyNamesFromOtherEnvironmentsStayInvisible(t *testing.T) {
	s := open(t)
	setup(t, s, "human", 1)
	if ok, _ := s.HasVersion(t.Context(), "staging", key, "v1"); ok {
		t.Fatal("staging can read prod content")
	}
}
