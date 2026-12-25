// Package agent runs beside an application, applies config to disk, watches
// the application's health and goes back by itself when it gets worse.
package agent

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"tidegate/internal/signing"
)

// App is the application this agent looks after.
type App interface {
	// Reload tells the application that a key changed. It returns ErrRefused
	// when the application answered that it cannot use the content.
	Reload(ctx context.Context, key string) error
	Healthy(ctx context.Context) error
}

var ErrRefused = errors.New("application refused the config")

type Assignment struct {
	Key        string
	Digest     string
	Generation int64
	Rollout    int64
	Signature  []byte
	Trial      time.Duration
}

type Options struct {
	Root          string
	Env           string
	VerifyKey     ed25519.PublicKey
	ProbeInterval time.Duration
	FailThreshold int // failing probes in a row that cause a revert
	// StartupGrace is how long a restarted agent waits for the control plane
	// before it falls back to the last known good version.
	StartupGrace time.Duration
}

func (o *Options) defaults() {
	if o.ProbeInterval == 0 {
		o.ProbeInterval = time.Second
	}
	if o.FailThreshold == 0 {
		o.FailThreshold = 3
	}
	if o.StartupGrace == 0 {
		o.StartupGrace = 10 * time.Second
	}
}

type fetchFunc func(ctx context.Context, key, digest string) ([]byte, error)

// keeper owns one key on one server. All its state is touched by one goroutine.
type keeper struct {
	key    string
	opts   Options
	app    App
	fetch  fetchFunc
	report func(key string, o Outcome)
	log    *slog.Logger
	disk   *disk
	state  State

	want       *Assignment // accepted but not on disk yet
	retryAt    time.Time
	trialUntil time.Time
	fails      int

	assignments chan Assignment
	stable      chan string
	connected   <-chan struct{}
}

func newKeeper(key string, opts Options, app App, fetch fetchFunc, report func(string, Outcome), connected <-chan struct{}, log *slog.Logger) (*keeper, error) {
	d, err := openDisk(opts.Root, opts.Env, key)
	if err != nil {
		return nil, err
	}
	k := &keeper{key: key, opts: opts, app: app, fetch: fetch, report: report, log: log.With("key", key), disk: d,
		assignments: make(chan Assignment, 16), stable: make(chan string, 16), connected: connected}
	if k.state, err = d.loadState(); err != nil {
		return nil, fmt.Errorf("state of %s: %w", key, err)
	}
	k.state.Key = key
	return k, nil
}

func (k *keeper) run(ctx context.Context) {
	if err := k.recover(ctx); err != nil {
		k.log.Error("recover after restart", "err", err)
	}
	probe := time.NewTicker(k.opts.ProbeInterval)
	defer probe.Stop()
	grace := time.NewTimer(k.opts.StartupGrace)
	defer grace.Stop()
	connected := k.connected
	for {
		var err error
		select {
		case <-ctx.Done():
			return
		case <-connected:
			// From here on, losing the control plane changes nothing.
			connected = nil
			grace.Stop()
		case <-grace.C:
			err = k.fallBack(ctx)
		case a := <-k.assignments:
			err = k.assign(ctx, a)
		case d := <-k.stable:
			k.state.Stable = d
			err = errors.Join(k.promote(), k.disk.saveState(k.state))
		case <-probe.C:
			err = k.probe(ctx)
		}
		if err != nil && ctx.Err() == nil {
			k.log.Error("agent step failed", "err", err)
		}
	}
}

// recover puts the disk into a safe state after a restart.
func (k *keeper) recover(ctx context.Context) error {
	if t := k.state.Trial; t != nil {
		return k.revert(ctx, "the server restarted during the trial")
	}
	if cur := k.disk.link("current"); cur != "" && !k.disk.verified(cur) {
		k.log.Error("current version is damaged on disk", "digest", cur)
		return k.useLastKnownGood(ctx)
	}
	return nil
}

// fallBack runs when the control plane cannot be reached after a restart.
func (k *keeper) fallBack(ctx context.Context) error {
	cur, lkg := k.disk.link("current"), k.disk.link("lkg")
	if cur == lkg || lkg == "" || k.state.Trial != nil {
		return nil
	}
	k.log.Warn("control plane unreachable after a restart, using the last known good version")
	return k.useLastKnownGood(ctx)
}

func (k *keeper) useLastKnownGood(ctx context.Context) error {
	lkg := k.disk.link("lkg")
	if !k.disk.verified(lkg) {
		k.log.Error("no usable copy of this key: the application has to follow its own default")
		lkg = ""
	}
	if err := k.disk.point("current", lkg); err != nil {
		return err
	}
	// Forget the last outcome: it described another version, so the current
	// assignment has to be applied again.
	k.state.Last = nil
	if err := k.disk.saveState(k.state); err != nil {
		return err
	}
	return k.reload(ctx)
}

func (k *keeper) assign(ctx context.Context, a Assignment) error {
	if a.Generation < k.state.Generation {
		return nil // an old message that arrived late
	}
	if last := k.state.Last; a.Generation == k.state.Generation {
		if last != nil && last.Generation == a.Generation {
			k.report(k.key, *last) // the control plane may have missed it
			return nil
		}
		if k.state.Trial != nil || k.want != nil {
			return nil // already working on it
		}
	}
	k.state.Generation, k.state.Rollout = a.Generation, a.Rollout
	k.want = nil
	current := k.disk.link("current")

	if rollout, ok := k.state.Refused[a.Digest]; ok && rollout == a.Rollout && a.Digest != current {
		return k.finish(Outcome{a.Digest, a.Generation, Reverted, "this version already failed here in this rollout"})
	}
	if a.Digest == current {
		if k.state.Trial != nil { // same version, newer generation: the trial goes on
			return k.disk.saveState(k.state)
		}
		return errors.Join(k.finish(Outcome{a.Digest, a.Generation, Applied, ""}), k.promote())
	}
	if err := k.disk.saveState(k.state); err != nil {
		return err
	}
	k.want = &a
	k.retryAt = time.Time{}
	return k.install(ctx)
}

// install downloads, verifies and activates the wanted version. A failed
// download is tried again on a later probe tick.
func (k *keeper) install(ctx context.Context) error {
	a := *k.want
	if !signing.ValidDigest(a.Digest) || !signing.Verify(k.opts.VerifyKey, k.opts.Env, k.key, a.Digest, a.Signature) {
		k.want = nil
		return k.finish(Outcome{a.Digest, a.Generation, Rejected, "the signature is not valid for this environment, key and digest"})
	}
	if !k.disk.verified(a.Digest) {
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		data, err := k.fetch(c, k.key, a.Digest)
		cancel()
		if err != nil {
			k.retryAt = time.Now().Add(2 * k.opts.ProbeInterval)
			return fmt.Errorf("download: %w", err)
		}
		if signing.Digest(data) != a.Digest {
			k.want = nil
			return k.finish(Outcome{a.Digest, a.Generation, Rejected, "the content does not match its digest"})
		}
		if err := k.disk.saveVersion(a.Digest, data); err != nil {
			return err
		}
	}
	k.want = nil
	k.disk.step("version written")
	if a.Digest == k.disk.link("lkg") {
		return k.restore(ctx, a)
	}

	// The marker is durable before the switch. A crash in between leaves a
	// marker without a switch, which recovery handles; the other order could
	// leave an unproven version that nobody knows is unproven.
	k.state.Trial = &Trial{a.Digest}
	if err := k.disk.saveState(k.state); err != nil {
		return err
	}
	k.disk.step("trial marker written")
	if err := k.disk.point("current", a.Digest); err != nil {
		return err
	}
	k.disk.step("switched")
	k.fails, k.trialUntil = 0, time.Now().Add(a.Trial)
	if err := k.reload(ctx); errors.Is(err, ErrRefused) {
		return k.revert(ctx, err.Error())
	} else if err != nil {
		k.log.Warn("reload", "err", err) // the probes decide
	}
	return nil
}

// restore goes back to the last known good version. It already proved itself,
// so there is no trial.
func (k *keeper) restore(ctx context.Context, a Assignment) error {
	if err := k.disk.point("current", a.Digest); err != nil {
		return err
	}
	k.disk.step("switched back")
	k.state.Trial, k.fails = nil, 0
	return errors.Join(k.reload(ctx), k.finish(Outcome{a.Digest, a.Generation, Applied, ""}))
}

// probe watches a version until the control plane confirms that its rollout
// completed. Passing the trial is not the end: the application can start
// failing minutes later.
func (k *keeper) probe(ctx context.Context) error {
	if k.want != nil && !time.Now().Before(k.retryAt) {
		return k.install(ctx)
	}
	current := k.disk.link("current")
	if k.state.Trial == nil && (current == "" || current == k.disk.link("lkg")) {
		return nil
	}
	c, cancel := context.WithTimeout(ctx, k.opts.ProbeInterval)
	err := k.app.Healthy(c)
	cancel()
	if ctx.Err() != nil {
		return nil // we are shutting down, that says nothing about the application
	}
	if err != nil {
		k.fails++
		if k.fails >= k.opts.FailThreshold {
			return k.revert(ctx, fmt.Sprintf("%d failed health probes in a row, last: %v", k.fails, err))
		}
		return nil
	}
	k.fails = 0
	if k.state.Trial != nil && !time.Now().Before(k.trialUntil) {
		k.state.Trial = nil
		return errors.Join(k.finish(Outcome{current, k.state.Generation, Applied, ""}), k.promote())
	}
	return nil
}

// revert leaves the current version and remembers never to try it again in
// the same rollout. The trial marker is cleared last, so a crash halfway
// simply repeats the revert.
func (k *keeper) revert(ctx context.Context, reason string) error {
	bad, rollout := k.disk.link("current"), k.state.Rollout
	if t := k.state.Trial; t != nil {
		bad = t.Digest // the crash may have come before the switch
	}
	k.log.Warn("reverting", "digest", bad, "reason", reason)
	lkg := k.disk.link("lkg")
	if !k.disk.verified(lkg) {
		k.log.Error("no usable copy of this key: the application has to follow its own default")
		lkg = ""
	}
	if err := k.disk.point("current", lkg); err != nil {
		return err
	}
	k.disk.step("reverted")
	if k.state.Refused == nil || len(k.state.Refused) > 50 {
		k.state.Refused = map[string]int64{}
	}
	k.state.Refused[bad] = rollout
	k.state.Trial, k.fails = nil, 0
	err := k.reload(ctx)
	return errors.Join(err, k.finish(Outcome{bad, k.state.Generation, Reverted, reason}))
}

// finish stores an outcome before reporting it, so it survives a crash.
func (k *keeper) finish(o Outcome) error {
	k.state.Last = &o
	if err := k.disk.saveState(k.state); err != nil {
		return err
	}
	k.report(k.key, o)
	return nil
}

// promote moves last known good, only to a version that the control plane
// confirmed for the whole fleet and that is not on trial here.
func (k *keeper) promote() error {
	current := k.disk.link("current")
	if k.state.Trial != nil || current == "" || current != k.state.Stable || current == k.disk.link("lkg") {
		return nil
	}
	if err := k.disk.point("lkg", current); err != nil {
		return err
	}
	return k.disk.prune()
}

func (k *keeper) reload(ctx context.Context) error {
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return k.app.Reload(c, k.key)
}
