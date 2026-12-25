// Package bench measures what the outage replays do not: false alarms,
// fan-out, reconnect storms and failover.
package bench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"

	pb "tidegate/gen/tidegate/v1"
	"tidegate/internal/agent"
	"tidegate/internal/rollout"
	"tidegate/internal/store"
	"tidegate/sim/harness"
	"tidegate/sim/replays"
	"tidegate/sim/services"
)

func percentile(d []float64, p float64) float64 {
	if len(d) == 0 {
		return 0
	}
	slices.Sort(d)
	return d[min(len(d)-1, int(p*float64(len(d))))]
}

// --- false alarms ---

type FalseAlarms struct {
	Rollouts     int            `json:"rollouts"`
	Completed    int            `json:"completed"`
	FalseAlarms  int            `json:"false_alarms"`
	States       map[string]int `json:"states"`
	Reasons      []string       `json:"reasons"`
	Evaluations  int            `json:"evaluations"`
	Failing      int            `json:"single_failing_evaluations"`
	MeasuredUnix int64          `json:"measured_unix"`
}

// startProxies runs edge proxies, half on each software version, with an agent
// beside each and steady traffic.
func startProxies(ctx context.Context, c *harness.Cluster, metrics *replays.Swap, n, rps int, key string) (stop func(), fleet *services.Fleet, err error) {
	fleet = &services.Fleet{}
	for i := range n {
		id, version := fmt.Sprintf("%s-%03d", c.RunID, i), []string{"v1", "v2"}[i%2]
		labels := map[string]string{"role": "edge", "proxy_version": version}
		p, err := services.NewProcess(id, labels, c.AgentRoot(id), "prod", key, func() services.App { return &services.BotProxy{Version: version} }, replays.TooManyFeatures)
		if err != nil {
			return nil, nil, err
		}
		fleet.Add(p)
		p.Start()
		cfg, err := c.AgentConfig(id, labels)
		if err != nil {
			return nil, nil, err
		}
		c.RunAgent(cfg, &agent.HTTPApp{HealthURL: p.URL("/healthz"), ReloadURL: p.URL("/tidegate/reload"), Client: &http.Client{}})
	}
	metrics.Set(fleet)
	if err := c.WaitOnline(ctx, n); err != nil {
		return nil, nil, err
	}
	loadCtx, stopLoad := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); (&services.Load{}).Run(loadCtx, fleet, rps) }()
	return func() {
		stopLoad()
		<-done
		for _, p := range fleet.Processes {
			p.Stop()
		}
	}, fleet, nil
}

// RunFalseAlarms rolls out harmless changes on a fleet with normal background
// errors. Several keys run in parallel; each has its own random canaries.
func RunFalseAlarms(ctx context.Context, env harness.Env, metrics *replays.Swap, rollouts, keys, fleetSize, rps int) (FalseAlarms, error) {
	res := FalseAlarms{States: map[string]int{}, MeasuredUnix: time.Now().Unix()}
	c, err := harness.Start(ctx, env, 2, "--time-scale", "0.05", "--trial", "2s")
	if err != nil {
		return res, err
	}
	defer c.Stop()
	stop, _, err := startProxies(ctx, c, metrics, fleetSize, rps, "none")
	if err != nil {
		return res, err
	}
	defer stop()

	name := func(k int) string { return fmt.Sprintf("edge/harmless-%d", k) }
	for k := range keys {
		yaml := fmt.Sprintf(`
key: %s
env: prod
source: human
format: text
selector: {role: edge}
strata: [proxy_version]
consumers: [{service: edge-proxy, tier: 1}]
checks:
  - {name: error-rate, type: ratio, bad: 'http_requests_total{code=~"5.."}', total: 'http_requests_total', min_requests: 200, max_abs_increase: 0.005, alpha: 0.01}
  - {name: zero-bot-score, type: ratio, bad: 'bot_score_total{score="0"}', total: 'bot_score_total', min_requests: 200, max_abs_increase: 0.10, alpha: 0.01}
  - {name: p99-latency, type: quantile, histogram: http_request_duration_seconds, quantile: 0.99, max_ratio: 1.5, min_requests: 200}
`, name(k))
		if err := c.PutKey(ctx, yaml, name(k), []byte("0")); err != nil {
			return res, err
		}
	}
	time.Sleep(15 * time.Second)

	var next atomic.Int64
	var mu sync.Mutex
	var wg sync.WaitGroup
	errs := make([]error, keys)
	for k := range keys {
		wg.Go(func() {
			for {
				n := next.Add(1)
				if n > int64(rollouts) {
					return
				}
				p, err := c.Publish(ctx, name(k), fmt.Appendf(nil, "change %d", n))
				if err != nil {
					errs[k] = err
					return
				}
				r, err := c.WaitRollout(ctx, p.RolloutId, 5*time.Minute)
				if err != nil {
					errs[k] = err
					return
				}
				events, err := c.Store.RolloutEvents(ctx, r.ID)
				if err != nil {
					errs[k] = err
					return
				}
				mu.Lock()
				res.Rollouts++
				res.States[string(r.State)]++
				for _, e := range events {
					if e.Kind == "evaluated" {
						res.Evaluations++
						if strings.Contains(string(e.Data), `"verdict": "FAIL"`) {
							res.Failing++
						}
					}
				}
				if r.State == rollout.Completed {
					res.Completed++
				} else {
					res.FalseAlarms++
					res.Reasons = append(res.Reasons, r.Reason)
				}
				mu.Unlock()
				if r.State == rollout.Paused { // free the key for the next one
					if _, err := c.Admin.Abort(ctx, connect.NewRequest(&pb.RolloutActionRequest{Id: r.ID, Reason: "measured"})); err != nil {
						errs[k] = err
						return
					}
				}
			}
		})
	}
	wg.Wait()
	return res, errors.Join(errs...)
}

// --- fan-out and reconnect ---

// nullApp stands for an application on a server in the fan-out benchmark.
type nullApp struct{ switched func() }

func (a nullApp) Reload(context.Context, string) error { a.switched(); return nil }
func (nullApp) Healthy(context.Context) error          { return nil }

type FanOut struct {
	Agents       int     `json:"agents"`
	P50Ms        float64 `json:"p50_ms"`
	P99Ms        float64 `json:"p99_ms"`
	MaxMs        float64 `json:"max_ms"`
	ConnectSec   float64 `json:"first_connect_seconds"`
	MeasuredUnix int64   `json:"measured_unix"`

	Reconnect []Reconnect `json:"reconnect"`
}

type Reconnect struct {
	Backoff       string  `json:"backoff"`
	AllBackSec    float64 `json:"all_back_seconds"`
	Rejected      float64 `json:"streams_rejected"`
	Attempts      float64 `json:"stream_attempts"`
	AttemptsPerOK float64 `json:"attempts_per_agent"`
	APIDuringP99  float64 `json:"api_p99_ms_during_storm"`
}

// RunFanOut measures the time from "this version is stable" to the switch on
// each server, then kills the whole control plane and times the way back.
func RunFanOut(ctx context.Context, env harness.Env, agents int, jitter bool, base *FanOut) error {
	c, err := harness.Start(ctx, env, 2, "--trial", "1s", "--lost-after", "30s")
	if err != nil {
		return err
	}
	defer c.Stop()

	const key = "bench/fanout"
	var mu sync.Mutex
	switched := make([]time.Time, agents)
	began := time.Now()
	for i := range agents {
		id := fmt.Sprintf("%s-%04d", c.RunID, i)
		cfg, err := c.AgentConfig(id, map[string]string{"role": "edge"})
		if err != nil {
			return err
		}
		cfg.Heartbeat = 5 * time.Second
		if !jitter {
			// What a simple client does: wait a fixed second and try again.
			cfg.Backoff = func(int) time.Duration { return time.Second }
		}
		c.RunAgent(cfg, nullApp{func() { mu.Lock(); switched[i] = time.Now(); mu.Unlock() }})
	}
	if err := c.WaitOnline(ctx, agents); err != nil {
		return err
	}
	if jitter {
		base.Agents, base.ConnectSec, base.MeasuredUnix = agents, time.Since(began).Seconds(), time.Now().Unix()
		if _, err := c.Admin.PutKey(ctx, connect.NewRequest(&pb.PutKeyRequest{DefinitionYaml: "{key: " + key + ", env: prod, format: text, selector: {role: edge}}"})); err != nil {
			return err
		}
		pub, err := c.Publish(ctx, key, []byte(strings.Repeat("x", 16<<10)))
		if err != nil {
			return err
		}
		start := time.Now()
		if _, err := c.Admin.SetFirstVersion(ctx, connect.NewRequest(&pb.SetFirstVersionRequest{Env: "prod", Key: key, Digest: pub.Digest})); err != nil {
			return err
		}
		if err := harness.Until(ctx, time.Minute, "all agents to switch", func() (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			return !slices.ContainsFunc(switched, time.Time.IsZero), nil
		}); err != nil {
			return err
		}
		var ms []float64
		for _, t := range switched {
			ms = append(ms, float64(t.Sub(start).Microseconds())/1000)
		}
		base.P50Ms, base.P99Ms, base.MaxMs = percentile(ms, 0.5), percentile(ms, 0.99), percentile(ms, 1)
		time.Sleep(3 * time.Second)
	}

	for _, r := range c.Replicas {
		r.Kill()
	}
	time.Sleep(5 * time.Second) // everybody notices and starts to retry
	for _, r := range c.Replicas {
		if err := r.Start(c.Binary()); err != nil {
			return err
		}
	}
	for _, r := range c.Replicas {
		if err := r.WaitReady(ctx); err != nil {
			return err
		}
	}
	back := time.Now()
	var api []float64
	if err := harness.Until(ctx, 2*time.Minute, "all agents to return", func() (bool, error) {
		t := time.Now()
		if _, err := c.Admin.ListKeys(ctx, connect.NewRequest(&pb.ListKeysRequest{})); err != nil {
			return false, err
		}
		api = append(api, float64(time.Since(t).Microseconds())/1000)
		n, err := metric(c, "tidegate_agents_connected")
		return int(n) >= agents, err
	}); err != nil {
		return err
	}
	rejected, err1 := metric(c, `tidegate_agent_streams_total{result="rejected"}`)
	accepted, err2 := metric(c, `tidegate_agent_streams_total{result="accepted"}`)
	name := "full jitter"
	if !jitter {
		name = "fixed 1s"
	}
	base.Reconnect = append(base.Reconnect, Reconnect{name, time.Since(back).Seconds(), rejected, rejected + accepted, (rejected + accepted) / float64(agents), percentile(api, 0.99)})
	return errors.Join(err1, err2)
}

// --- failover ---

type Failover struct {
	Runs         int       `json:"runs"`
	LeaseTTLSec  float64   `json:"lease_ttl_seconds"`
	TakeoverSec  []float64 `json:"takeover_seconds"`
	P50Sec       float64   `json:"p50_seconds"`
	MaxSec       float64   `json:"max_seconds"`
	WavesSkipped int       `json:"waves_skipped_or_repeated"`
	Unfinished   int       `json:"rollouts_not_completed"`
	MeasuredUnix int64     `json:"measured_unix"`
}

// RunFailover kills the replica that drives a rollout, in the middle of a
// wave, and checks that the other one carries on without skipping or
// repeating anything.
func RunFailover(ctx context.Context, env harness.Env, runs int) (Failover, error) {
	res := Failover{LeaseTTLSec: 5, MeasuredUnix: time.Now().Unix()}
	c, err := harness.Start(ctx, env, 2, "--time-scale", "0.05", "--trial", "1s")
	if err != nil {
		return res, err
	}
	defer c.Stop()
	const n, key = 20, "bench/failover"
	for i := range n {
		cfg, err := c.AgentConfig(fmt.Sprintf("%s-%02d", c.RunID, i), map[string]string{"role": "edge"})
		if err != nil {
			return res, err
		}
		c.RunAgent(cfg, nullApp{func() {}})
	}
	if err := c.WaitOnline(ctx, n); err != nil {
		return res, err
	}
	if err := c.PutKey(ctx, "{key: "+key+", env: prod, format: text, selector: {role: edge}}", key, []byte("0")); err != nil {
		return res, err
	}
	for i := range runs {
		// The API client talks to replica 0, so publish while both are up.
		p, err := c.Publish(ctx, key, fmt.Appendf(nil, "%d", i+1))
		if err != nil {
			return res, err
		}
		if err := harness.Until(ctx, time.Minute, "wave 1 to bake", func() (bool, error) {
			r, err := c.Store.LoadRollout(ctx, p.RolloutId)
			return err == nil && r.Phase == rollout.Baking && r.CurrentWave == 1+i%2, err
		}); err != nil {
			return res, err
		}
		holder, err := c.Store.LeaseHolder(ctx, "rollout-driver")
		if err != nil {
			return res, err
		}
		victim := c.Replicas[slices.IndexFunc(c.Replicas, func(r *harness.Replica) bool { return r.Name == holder })]
		victim.Kill()
		killed := time.Now()
		if err := harness.Until(ctx, time.Minute, "a new driver", func() (bool, error) {
			h, err := c.Store.LeaseHolder(ctx, "rollout-driver")
			return err == nil && h != holder, nil
		}); err != nil {
			return res, err
		}
		res.TakeoverSec = append(res.TakeoverSec, time.Since(killed).Seconds())
		r, err := c.WaitRollout(ctx, p.RolloutId, 3*time.Minute)
		if err != nil {
			return res, err
		}
		if r.State != rollout.Completed {
			res.Unfinished++
		}
		events, err := c.Store.RolloutEvents(ctx, r.ID)
		if err != nil {
			return res, err
		}
		if !eachWaveOnce(events, r.Waves) {
			res.WavesSkipped++
		}
		if err := victim.Start(c.Binary()); err != nil {
			return res, err
		}
		if err := victim.WaitReady(ctx); err != nil {
			return res, err
		}
		if err := c.WaitOnline(ctx, n); err != nil {
			return res, err
		}
	}
	res.Runs = runs
	res.P50Sec, res.MaxSec = percentile(slices.Clone(res.TakeoverSec), 0.5), slices.Max(res.TakeoverSec)
	return res, nil
}

func eachWaveOnce(events []store.Event, waves int) bool {
	want := 1
	for _, e := range events {
		if e.Kind != "wave_released" {
			continue
		}
		var d struct{ Wave int }
		if json.Unmarshal(e.Data, &d) != nil || d.Wave != want {
			return false
		}
		want++
	}
	return want == waves+1
}

// Tmpfs warns when agents' many small fsyncs would measure the laptop's disk.
func Tmpfs(dir string) {
	if !strings.HasPrefix(dir, "/dev/shm") {
		fmt.Fprintln(os.Stderr, "note: agents write to", dir, "- use --work /dev/shm/x to keep one disk from standing in for a thousand")
	}
}

// metric adds one series up over all replicas.
func metric(c *harness.Cluster, series string) (float64, error) {
	total := 0.0
	for _, r := range c.Replicas {
		resp, err := http.Get(r.AdminURL + "/metrics")
		if err != nil {
			return 0, err
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return 0, err
		}
		for line := range strings.Lines(string(b)) {
			if rest, ok := strings.CutPrefix(line, series+" "); ok {
				v, err := strconv.ParseFloat(strings.TrimSpace(rest), 64)
				if err != nil {
					return 0, err
				}
				total += v
			}
		}
	}
	return total, nil
}
