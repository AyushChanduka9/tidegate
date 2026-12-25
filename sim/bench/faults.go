package bench

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"sync"
	"time"

	"connectrpc.com/connect"

	pb "tidegate/gen/tidegate/v1"
	"tidegate/internal/rollout"
	"tidegate/sim/harness"
	"tidegate/sim/replays"
	"tidegate/sim/services"
)

// link is a TCP connection to a dependency that can be cut and restored.
type link struct {
	target string
	l      net.Listener
	mu     sync.Mutex
	down   bool
	conns  map[net.Conn]bool
}

func newLink(target string) (*link, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	k := &link{target: target, l: l, conns: map[net.Conn]bool{}}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go k.serve(c)
		}
	}()
	return k, nil
}

func (k *link) track(c net.Conn) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.down {
		c.Close()
		return false
	}
	k.conns[c] = true
	return true
}

func (k *link) serve(in net.Conn) {
	if !k.track(in) {
		return
	}
	defer in.Close()
	out, err := net.DialTimeout("tcp", k.target, 5*time.Second)
	if err != nil || !k.track(out) {
		return
	}
	defer out.Close()
	go func() { _, _ = io.Copy(out, in); out.Close() }()
	_, _ = io.Copy(in, out)
}

func (k *link) set(down bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.down = down
	if down {
		for c := range k.conns {
			c.Close()
		}
		clear(k.conns)
	}
}

// through puts a link in front of the host in rawURL.
func through(rawURL, defaultPort string) (*link, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, "", err
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(host, defaultPort)
	}
	k, err := newLink(host)
	if err != nil {
		return nil, "", err
	}
	u.Host = k.l.Addr().String()
	return k, u.String(), nil
}

type Fault struct {
	Name         string  `json:"name"`
	Expected     string  `json:"expected"`
	Observed     string  `json:"observed"`
	OK           bool    `json:"ok"`
	Seconds      float64 `json:"seconds"`
	MeasuredUnix int64   `json:"measured_unix"`
}

const faultKey = "edge/bot-features"

func featureFile(count, n int) []byte {
	type f struct {
		Name   string  `json:"name"`
		Weight float64 `json:"weight"`
	}
	list := make([]f, count)
	for i := range list {
		list[i] = f{fmt.Sprintf("feature_%03d", i), float64((i+n)%100) / 100}
	}
	b, _ := json.Marshal(map[string]any{"features": list})
	return b
}

// RunFaults takes away one dependency at a time in the middle of a rollout.
func RunFaults(ctx context.Context, env harness.Env, metrics *replays.Swap) ([]Fault, error) {
	var out []Fault
	for _, f := range []func(context.Context, harness.Env, *replays.Swap) (Fault, error){prometheusDown, postgresDown, controlPlaneDown} {
		r, err := f(ctx, env, metrics)
		if err != nil {
			return out, fmt.Errorf("%s: %w", r.Name, err)
		}
		r.MeasuredUnix = time.Now().Unix()
		out = append(out, r)
	}
	return out, nil
}

const faultFleet = 20

func faultCluster(ctx context.Context, env harness.Env, metrics *replays.Swap, flags ...string) (*harness.Cluster, *services.Fleet, func(), error) {
	c, err := harness.Start(ctx, env, 2, append([]string{"--time-scale", "0.05", "--trial", "3s", "--lost-after", "8s", "--dispatch-timeout", "20s"}, flags...)...)
	if err != nil {
		return nil, nil, nil, err
	}
	stop, fleet, err := startProxies(ctx, c, metrics, faultFleet, 50, faultKey)
	if err != nil {
		c.Stop()
		return nil, nil, nil, err
	}
	end := func() { stop(); c.Stop() }
	yaml := `
key: ` + faultKey + `
env: prod
source: human
selector: {role: edge}
strata: [proxy_version]
consumers: [{service: edge-proxy, tier: 1}]
checks:
  - {name: error-rate, type: ratio, bad: 'http_requests_total{code=~"5.."}', total: 'http_requests_total', min_requests: 200, max_abs_increase: 0.01, alpha: 0.01}
`
	if err := c.PutKey(ctx, yaml, faultKey, featureFile(60, 0)); err != nil {
		end()
		return nil, nil, nil, err
	}
	time.Sleep(15 * time.Second)
	return c, fleet, end, nil
}

func waitPhase(ctx context.Context, c *harness.Cluster, id int64, wave int, phase rollout.Phase) error {
	return harness.Until(ctx, time.Minute, fmt.Sprintf("wave %d to reach %s", wave, phase), func() (bool, error) {
		r, err := c.Store.LoadRollout(ctx, id)
		return err == nil && r.CurrentWave == wave && r.Phase == phase, err
	})
}

func prometheusDown(ctx context.Context, env harness.Env, metrics *replays.Swap) (Fault, error) {
	f := Fault{Name: "Prometheus stops during wave 1", Expected: "the rollout pauses in wave 1, and completes after Prometheus is back and a person resumes it"}
	k, u, err := through(env.Prometheus, "80")
	if err != nil {
		return f, err
	}
	defer k.l.Close()
	env.Prometheus = u
	c, _, end, err := faultCluster(ctx, env, metrics)
	if err != nil {
		return f, err
	}
	defer end()
	p, err := c.Publish(ctx, faultKey, featureFile(60, 1))
	if err != nil {
		return f, err
	}
	if err := waitPhase(ctx, c, p.RolloutId, 1, rollout.Baking); err != nil {
		return f, err
	}
	k.set(true)
	began := time.Now()
	r, err := c.WaitRollout(ctx, p.RolloutId, 3*time.Minute)
	if err != nil {
		return f, err
	}
	f.Seconds = time.Since(began).Seconds()
	f.Observed = fmt.Sprintf("%s in wave %d of %d (%s)", r.State, r.CurrentWave, r.Waves, r.Reason)
	f.OK = r.State == rollout.Paused && r.CurrentWave == 1
	k.set(false)
	time.Sleep(15 * time.Second)
	if _, err := c.Admin.Resume(ctx, connect.NewRequest(&pb.RolloutActionRequest{Id: r.ID, Reason: "Prometheus is back"})); err != nil {
		return f, err
	}
	if err := harness.Until(ctx, 5*time.Second, "resume", func() (bool, error) {
		r, err := c.Store.LoadRollout(ctx, p.RolloutId)
		return err == nil && r.State == rollout.Running, err
	}); err != nil {
		return f, err
	}
	if r, err = c.WaitRollout(ctx, p.RolloutId, 5*time.Minute); err != nil {
		return f, err
	}
	f.Observed += fmt.Sprintf("; after resuming: %s", r.State)
	f.OK = f.OK && r.State == rollout.Completed
	return f, nil
}

func postgresDown(ctx context.Context, env harness.Env, metrics *replays.Swap) (Fault, error) {
	const outage = 20 * time.Second
	f := Fault{Name: "Postgres is gone for 20 s during wave 1", Expected: "no server is declared lost, no wave is skipped or repeated, and the rollout completes"}
	k, u, err := through(env.DSN, "5432")
	if err != nil {
		return f, err
	}
	defer k.l.Close()
	env.DSN = u
	c, _, end, err := faultCluster(ctx, env, metrics)
	if err != nil {
		return f, err
	}
	defer end()
	p, err := c.Publish(ctx, faultKey, featureFile(60, 1))
	if err != nil {
		return f, err
	}
	if err := waitPhase(ctx, c, p.RolloutId, 1, rollout.Baking); err != nil {
		return f, err
	}
	k.set(true)
	time.Sleep(outage)
	k.set(false)
	back := time.Now()
	r, err := c.WaitRollout(ctx, p.RolloutId, 5*time.Minute)
	if err != nil {
		return f, err
	}
	f.Seconds = time.Since(back).Seconds()
	events, err := c.Store.RolloutEvents(ctx, r.ID)
	if err != nil {
		return f, err
	}
	lost := 0
	for _, t := range r.Targets {
		if t.Status == rollout.Lost {
			lost++
		}
	}
	once := eachWaveOnce(events, r.Waves)
	f.Observed = fmt.Sprintf("%s, %d servers lost, every wave released exactly once: %v", r.State, lost, once)
	if r.State != rollout.Completed {
		f.Observed += " (" + r.Reason + ")"
	}
	f.OK = r.State == rollout.Completed && lost == 0 && once
	return f, nil
}

// controlPlaneDown uses a file that hurts the two proxy versions differently:
// v2 crashes, which its agent sees, and v1 answers wrongly, which no health
// probe sees. So v2 must recover alone, and v1 has to wait.
func controlPlaneDown(ctx context.Context, env harness.Env, metrics *replays.Swap) (Fault, error) {
	f := Fault{Name: "Every control plane replica dies while a bad config is on trial in wave 1", Expected: "crashing servers go back by themselves; servers that answer wrongly without crashing wait for a replica, and then roll back"}
	c, fleet, end, err := faultCluster(ctx, env, metrics, "--unsafe-guards-off")
	if err != nil {
		return f, err
	}
	defer end()
	broken := func(version string) (exposed, broken int) {
		for _, p := range fleet.Processes {
			if e := p.Exposure(); e.Exposed && p.Labels["proxy_version"] == version {
				exposed++
				if !e.Recovered {
					broken++
				}
			}
		}
		return exposed, broken
	}
	p, err := c.Publish(ctx, faultKey, featureFile(240, 1))
	if err != nil {
		return f, err
	}
	if err := harness.Until(ctx, 30*time.Second, "both versions to get the bad config", func() (bool, error) {
		v1, _ := broken("v1")
		v2, _ := broken("v2")
		return v1 > 0 && v2 > 0, nil
	}); err != nil {
		return f, err
	}
	died := time.Now()
	for _, r := range c.Replicas {
		r.Kill()
	}
	if err := harness.Until(ctx, time.Minute, "crashing servers to recover alone", func() (bool, error) { _, n := broken("v2"); return n == 0, nil }); err != nil {
		f.Observed = err.Error()
		return f, nil
	}
	f.Seconds = time.Since(died).Seconds()
	time.Sleep(10 * time.Second)
	_, crashing := broken("v2")
	_, silent := broken("v1")
	for _, r := range c.Replicas {
		if err := r.Start(c.Binary()); err != nil {
			return f, err
		}
	}
	for _, r := range c.Replicas {
		if err := r.WaitReady(ctx); err != nil {
			return f, err
		}
	}
	r, err := c.WaitRollout(ctx, p.RolloutId, 3*time.Minute)
	if err != nil {
		return f, err
	}
	err = harness.Until(ctx, 20*time.Second, "everybody to be healthy", func() (bool, error) { _, a := broken("v1"); _, b := broken("v2"); return a+b == 0, nil })
	f.Observed = fmt.Sprintf("the crashing server was healthy again after %.1f s with no control plane; %d wrongly answering server stayed on the bad config until a replica was back; then %s in wave %d, all healthy: %v",
		f.Seconds, silent, r.State, r.CurrentWave, err == nil)
	f.OK = crashing == 0 && r.State == rollout.RolledBack && r.CurrentWave == 1 && err == nil
	return f, nil
}
