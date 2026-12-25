package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"tidegate/internal/signing"
)

const key, env = "edge/features", "prod"

// rig is one server: a disk, an application that breaks on some versions and a
// control plane that may or may not answer. Tests run on synctest's fake clock.
type rig struct {
	t        *testing.T
	pub      ed25519.PublicKey
	priv     ed25519.PrivateKey
	root     string
	content  map[string]string // digest -> content
	breaks   map[string]bool   // digests that break the application
	refuses  map[string]bool   // digests the application refuses on reload
	fetchErr error
	outcomes []Outcome
	reloads  int
	k        *keeper
	stop     context.CancelFunc
	mu       sync.Mutex // the test changes the world while the agent runs
	done     chan struct{}
}

func newRig(t *testing.T) *rig {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	return &rig{t: t, pub: pub, priv: priv, root: t.TempDir(), content: map[string]string{}, breaks: map[string]bool{}, refuses: map[string]bool{}}
}

func (r *rig) current() string { return r.k.disk.link("current") }

func (r *rig) Healthy(context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.breaks[r.current()] {
		return errors.New("crashing")
	}
	return nil
}

func (r *rig) Reload(context.Context, string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reloads++
	if r.refuses[r.current()] {
		return fmt.Errorf("%w: too many features", ErrRefused)
	}
	return nil
}

func (r *rig) fetch(_ context.Context, _, digest string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return []byte(r.content[digest]), r.fetchErr
}

func (r *rig) set(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f()
}

func (r *rig) report(_ string, o Outcome) { r.set(func() { r.outcomes = append(r.outcomes, o) }) }

// start boots the agent. connected says whether the control plane answers.
func (r *rig) start(connected bool) {
	up := make(chan struct{})
	if connected {
		close(up)
	}
	opts := Options{Root: r.root, Env: env, VerifyKey: r.pub}
	opts.defaults()
	k, err := newKeeper(key, opts, r, r.fetch, r.report, up, slog.New(slog.DiscardHandler))
	if err != nil {
		r.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.k, r.stop, r.done = k, cancel, make(chan struct{})
	go func() { defer close(r.done); k.run(ctx) }()
	synctest.Wait()
}

func (r *rig) kill() { r.stop(); <-r.done }

func (r *rig) version(content string) string {
	d := signing.Digest([]byte(content))
	r.set(func() { r.content[d] = content })
	return d
}

func (r *rig) assign(digest string, gen, rollout int64) {
	r.k.assignments <- Assignment{key, digest, gen, rollout, signing.Sign(r.priv, env, key, digest), 10 * time.Second}
	synctest.Wait()
}

func (r *rig) wait(d time.Duration) { time.Sleep(d); synctest.Wait() } // fake time

func (r *rig) lastOutcome() Outcome {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.outcomes) == 0 {
		return Outcome{}
	}
	return r.outcomes[len(r.outcomes)-1]
}

func (r *rig) want(current string, res Result) {
	r.t.Helper()
	if r.current() != current {
		r.t.Fatalf("current is %.8s, want %.8s", r.current(), current)
	}
	if res != "" && r.lastOutcome().Result != res {
		r.t.Fatalf("last outcome is %+v, want %s", r.lastOutcome(), res)
	}
}

// stableV1 brings the server to a confirmed first version.
func (r *rig) stableV1() string {
	v1 := r.version("one")
	r.start(true)
	r.assign(v1, 1, 0)
	r.k.stable <- v1
	r.wait(12 * time.Second)
	r.want(v1, Applied)
	if r.k.disk.link("lkg") != v1 {
		r.t.Fatal("a confirmed version must become last known good")
	}
	return v1
}

func run(t *testing.T, f func(*testing.T, *rig)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		f(t, r)
		if r.stop != nil {
			r.kill()
		}
	})
}

func TestLocalTrialAloneDoesNotMoveLastKnownGood(t *testing.T) {
	run(t, func(t *testing.T, r *rig) {
		v1 := r.stableV1()
		v2 := r.version("two")
		r.assign(v2, 2, 7)
		r.wait(9 * time.Second)
		if r.lastOutcome().Digest == v2 {
			t.Fatal("reported before the trial was over")
		}
		r.wait(3 * time.Second)
		r.want(v2, Applied)
		if r.k.disk.link("lkg") != v1 {
			t.Fatal("last known good moved without the control plane's confirmation")
		}
		r.k.stable <- v2
		synctest.Wait()
		if r.k.disk.link("lkg") != v2 {
			t.Fatal("confirmed version was not promoted")
		}
	})
}

func TestRevertsBadVersionAndRefusesItAfterwards(t *testing.T) {
	run(t, func(t *testing.T, r *rig) {
		v1 := r.stableV1()
		v2 := r.version("two")
		r.set(func() { r.breaks[v2] = true })
		r.assign(v2, 2, 7)
		r.want(v2, "")
		r.wait(4 * time.Second)
		r.want(v1, Reverted)
		var reloads int
		r.set(func() { reloads = r.reloads })
		r.assign(v2, 3, 7) // same rollout again
		r.want(v1, Reverted)
		var after int
		r.set(func() { after = r.reloads })
		if after != reloads {
			t.Fatal("tried a version again that had already failed: revert loop")
		}
		r.set(func() { delete(r.breaks, v2) })
		r.assign(v2, 4, 8) // a new rollout may try
		r.wait(12 * time.Second)
		r.want(v2, Applied)
	})
}

func TestApplicationCanRefuseImmediately(t *testing.T) {
	run(t, func(t *testing.T, r *rig) {
		v1 := r.stableV1()
		v2 := r.version("two")
		r.set(func() { r.refuses[v2] = true })
		r.assign(v2, 2, 7)
		r.want(v1, Reverted) // without waiting for any probe
	})
}

func TestRevertsLateFailure(t *testing.T) {
	run(t, func(t *testing.T, r *rig) {
		v1 := r.stableV1()
		v2 := r.version("two")
		r.assign(v2, 2, 7)
		r.wait(12 * time.Second)
		r.want(v2, Applied)
		r.set(func() { r.breaks[v2] = true }) // starts failing while the rollout goes on
		r.wait(4 * time.Second)
		r.want(v1, Reverted)
	})
}

func TestOneFailedProbeIsNotARevert(t *testing.T) {
	run(t, func(t *testing.T, r *rig) {
		r.stableV1()
		v2 := r.version("two")
		r.assign(v2, 2, 7)
		r.set(func() { r.breaks[v2] = true })
		r.wait(1500 * time.Millisecond)
		r.set(func() { delete(r.breaks, v2) })
		r.wait(12 * time.Second)
		r.want(v2, Applied)
	})
}

func TestTamperedContentIsNeverApplied(t *testing.T) {
	run(t, func(t *testing.T, r *rig) {
		v1 := r.stableV1()
		v2 := r.version("two")
		r.set(func() { r.content[v2] = "tampered" })
		r.assign(v2, 2, 7)
		r.want(v1, Rejected)

		v3 := r.version("three") // signed for another key
		r.k.assignments <- Assignment{key, v3, 3, 7, signing.Sign(r.priv, env, "other/key", v3), time.Second}
		synctest.Wait()
		r.want(v1, Rejected)
	})
}

func TestOldGenerationsAreIgnored(t *testing.T) {
	run(t, func(t *testing.T, r *rig) {
		r.stableV1()
		v2, v3 := r.version("two"), r.version("three")
		r.assign(v3, 5, 8)
		r.assign(v2, 4, 7)
		r.wait(12 * time.Second)
		r.want(v3, Applied)
	})
}

func TestRollbackInterruptsATrial(t *testing.T) {
	run(t, func(t *testing.T, r *rig) {
		v1 := r.stableV1()
		v2 := r.version("two")
		r.assign(v2, 2, 7)
		r.wait(2 * time.Second)
		r.assign(v1, 3, 7)
		r.want(v1, Applied)
		if r.k.state.Trial != nil {
			t.Fatal("trial marker left behind")
		}
	})
}

func TestDownloadIsRetried(t *testing.T) {
	run(t, func(t *testing.T, r *rig) {
		v1 := r.stableV1()
		v2 := r.version("two")
		r.set(func() { r.fetchErr = errors.New("connection reset") })
		r.assign(v2, 2, 7)
		r.wait(5 * time.Second)
		r.want(v1, "")
		r.set(func() { r.fetchErr = nil })
		r.wait(15 * time.Second)
		r.want(v2, Applied)
	})
}

func TestLosingTheControlPlaneChangesNothing(t *testing.T) {
	run(t, func(t *testing.T, r *rig) {
		r.stableV1()
		v2 := r.version("two")
		r.assign(v2, 2, 7)
		r.wait(12 * time.Second)
		r.set(func() { r.fetchErr = errors.New("control plane down") })
		r.wait(24 * time.Hour)
		r.want(v2, Applied)
	})
}

func TestRestartWithoutControlPlaneUsesLastKnownGood(t *testing.T) {
	run(t, func(t *testing.T, r *rig) {
		v1 := r.stableV1()
		v2 := r.version("two")
		r.assign(v2, 2, 7)
		r.wait(12 * time.Second)
		r.kill()
		r.start(false)
		r.wait(9 * time.Second)
		r.want(v2, "") // still waiting for an answer
		r.wait(2 * time.Second)
		r.want(v1, "")
		// The same assignment after the outage has to work again.
		r.assign(v2, 2, 7)
		r.wait(12 * time.Second)
		r.want(v2, Applied)
	})
}

func TestRestartWithControlPlaneKeepsTheVersion(t *testing.T) {
	run(t, func(t *testing.T, r *rig) {
		r.stableV1()
		v2 := r.version("two")
		r.assign(v2, 2, 7)
		r.wait(12 * time.Second)
		r.kill()
		r.set(func() { r.outcomes = nil })
		r.start(true)
		r.assign(v2, 2, 7)
		r.wait(time.Minute)
		r.want(v2, Applied)
	})
}

func TestDamagedFileOnDisk(t *testing.T) {
	run(t, func(t *testing.T, r *rig) {
		v1 := r.stableV1()
		v2 := r.version("two")
		r.assign(v2, 2, 7)
		r.wait(12 * time.Second)
		r.kill()
		if err := os.WriteFile(r.k.disk.path("versions/"+v2), []byte("bit rot"), 0o644); err != nil {
			t.Fatal(err)
		}
		r.start(false)
		r.want(v1, "")
	})
}

type crash struct{ at string }

// TestCrashAtEveryStep cuts the power between any two durable steps. Whatever
// the disk looks like then, the next boot without a control plane has to end
// on the last known good version, and must not lose the ability to continue.
func TestCrashAtEveryStep(t *testing.T) {
	for _, at := range []string{"version written", "trial marker written", "switched", "reverted", "switched back"} {
		t.Run(at, func(t *testing.T) {
			run(t, func(t *testing.T, r *rig) {
				v1 := r.stableV1()
				r.kill()
				v2 := r.version("two")
				r.set(func() { r.breaks[v2] = true })
				crashed := func() (hit bool) {
					defer func() {
						if c, ok := recover().(crash); ok {
							hit = c.at == at
						}
					}()
					k := r.k
					k.disk.step = func(s string) {
						if s == at {
							panic(crash{s})
						}
					}
					ctx := context.Background()
					sign := func(d string) []byte { return signing.Sign(r.priv, env, key, d) }
					_ = k.assign(ctx, Assignment{key, v2, 2, 7, sign(v2), 10 * time.Second})
					if at == "switched back" {
						_ = k.assign(ctx, Assignment{key, v1, 3, 7, sign(v1), 10 * time.Second})
					}
					for range 5 {
						_ = k.probe(ctx)
					}
					return false
				}()
				if !crashed {
					t.Fatal("the crash point was never reached")
				}
				r.start(false)
				r.wait(15 * time.Second)
				r.want(v1, "")
				if r.k.state.Trial != nil {
					t.Fatal("trial marker left behind")
				}
				v3 := r.version("three")
				r.assign(v3, 9, 9)
				r.wait(12 * time.Second)
				r.want(v3, Applied)
			})
		})
	}
}

func TestPruneKeepsCurrentAndLastKnownGood(t *testing.T) {
	run(t, func(t *testing.T, r *rig) {
		v1 := r.stableV1()
		var last string
		for i := range int64(12) {
			last = r.version(strings.Repeat("x", int(i)+1))
			r.assign(last, i+2, i+10)
			r.wait(12 * time.Second)
		}
		if err := r.k.disk.prune(); err != nil {
			t.Fatal(err)
		}
		files, _ := os.ReadDir(r.k.disk.path("versions"))
		if len(files) != keepVersions+2 || !r.k.disk.verified(v1) || !r.k.disk.verified(last) {
			t.Fatalf("%d versions left", len(files))
		}
	})
}
