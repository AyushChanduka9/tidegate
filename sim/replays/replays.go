// Package replays plays public outages again, with and without Tidegate, and
// measures the difference.
package replays

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"tidegate/internal/agent"
	"tidegate/sim/harness"
	"tidegate/sim/services"
)

type Mode string

const (
	PushAll   Mode = "push to all"
	GuardsOff Mode = "tidegate, guards off"
	NoStrata  Mode = "tidegate, guards and strata off"
	Full      Mode = "tidegate, full"
)

// Replay describes one outage.
type Replay struct {
	Name      string
	Title     string
	Key       string
	KeyYAML   string
	Modes     []Mode
	NewApp    func(version string) services.App
	OldShare  float64 // share of the fleet on software version v1
	Good      func(n int) []byte
	Bad       func(n int) []byte
	IsBad     func([]byte) bool
	Generator time.Duration // time between generated files; 0: one bad push by a person
}

type Result struct {
	Replay       string  `json:"replay"`
	Mode         Mode    `json:"mode"`
	Fleet        int     `json:"fleet"`
	Exposed      int     `json:"exposed"`
	Requests     int64   `json:"requests"`
	Failed       int64   `json:"failed_requests"`
	Silent       int64   `json:"wrong_answers"`
	Recovered    bool    `json:"recovered"`
	RecoverySec  float64 `json:"recovery_seconds"`
	WindowSec    float64 `json:"window_seconds"`
	Crashes      int     `json:"process_crashes"`
	Published    int     `json:"versions_published"`
	Frozen       bool    `json:"key_frozen"`
	CaughtBy     string  `json:"caught_by"`
	FinalStates  string  `json:"rollout_states"`
	TimeScale    float64 `json:"time_scale"`
	MeasuredUnix int64   `json:"measured_unix"`
}

const checksYAML = `
checks:
  - {name: error-rate, type: ratio, bad: 'http_requests_total{code=~"5.."}', total: 'http_requests_total', min_requests: 200, max_abs_increase: 0.01, alpha: 0.01}
`

const zeroScoreYAML = `  - {name: zero-bot-score, type: ratio, bad: 'bot_score_total{score="0"}', total: 'bot_score_total', min_requests: 200, max_abs_increase: 0.10, alpha: 0.01}
`

func features(n, count int, duplicate bool) []byte {
	var f services.BotFeatures
	for i := range count {
		name := i
		if duplicate {
			name = i % 60 // the real file repeated its rows
		}
		f.Features = append(f.Features, services.BotFeature{Name: fmt.Sprintf("feature_%03d", name), Weight: float64((i*7+n)%100) / 100})
	}
	return marshal(f)
}

func marshal(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func ptr(s string) *string { return &s }

// TooManyFeatures recognises the generated file that breaks the proxies.
func TooManyFeatures(b []byte) bool {
	var f services.BotFeatures
	return json.Unmarshal(b, &f) == nil && len(f.Features) > 200
}

func botReplay(name, title string, oldShare float64) Replay {
	return Replay{
		Name: name, Title: title, Key: "edge/bot-features", OldShare: oldShare, Modes: []Mode{PushAll, GuardsOff, Full}, Generator: 5 * time.Second,
		NewApp: func(v string) services.App { return &services.BotProxy{Version: v} },
		Good:   func(n int) []byte { return features(n, 60, false) },
		Bad:    func(n int) []byte { return features(n, 240, true) },
		IsBad:  TooManyFeatures,
		KeyYAML: `
key: edge/bot-features
env: prod
owner: bot-team
description: Features that the bot detection model reads for every request.
source: machine
selector: {role: edge}
strata: [proxy_version]
consumers: [{service: edge-proxy, tier: 1}]
guards:
  max_bytes: 1048576
  max_growth_ratio: 1.5
  max_items: {path: "$.features", limit: 200}
  schema_inline: '{"type":"object","required":["features"],"properties":{"features":{"type":"array","minItems":1,"items":{"type":"object","required":["name","weight"]}}}}'
plan: {profile: medium}
` + checksYAML + zeroScoreYAML,
	}
}

// All lists every replay by name.
var All = []Replay{
	botReplay("bot-features", "Cloudflare, 18 Nov 2025: oversized generated file, mixed fleet", 0.3),
	botReplay("bot-features-v1", "The same file on a fleet where nothing crashes", 1),
	{
		Name: "killswitch", Title: "Cloudflare, 5 Dec 2025: valid switch that breaks only the old proxy", Key: "edge/waf-rules",
		OldShare: 0.1, Modes: []Mode{PushAll, NoStrata, GuardsOff, Full},
		NewApp: func(v string) services.App { return &services.RulesProxy{Version: v} },
		Good:   func(int) []byte { return rules(true) },
		Bad:    func(int) []byte { return rules(false) },
		IsBad: func(b []byte) bool {
			var r services.Rules
			return json.Unmarshal(b, &r) == nil && len(r.Rules) > 0 && !r.Rules[0].Enabled
		},
		KeyYAML: `
key: edge/waf-rules
env: prod
owner: waf-team
description: Firewall rules, including switches for internal test rules.
source: human
selector: {role: edge}
strata: [proxy_version]
consumers: [{service: edge-proxy, tier: 1}]
guards:
  max_growth_ratio: 1.5
  schema_inline: '{"type":"object","required":["rules"],"properties":{"rules":{"type":"array","items":{"type":"object","required":["id","type","enabled"],"properties":{"enabled":{"type":"boolean"}}}}}}'
plan: {profile: medium}
` + checksYAML,
	},
	{
		Name: "blank-policy", Title: "Google Cloud, 12 Jun 2025: policy row with a blank field", Key: "quota/policies",
		OldShare: 0, Modes: []Mode{PushAll, GuardsOff, Full},
		NewApp: func(string) services.App { return &services.QuotaService{} },
		Good:   func(int) []byte { return policies(ptr("eu")) },
		Bad:    func(int) []byte { return policies(nil) },
		IsBad: func(b []byte) bool {
			var p services.Policies
			if json.Unmarshal(b, &p) != nil {
				return false
			}
			for _, x := range p.Policies {
				if x.Region == nil {
					return true
				}
			}
			return false
		},
		KeyYAML: `
key: quota/policies
env: prod
owner: quota-team
description: Quota limits per region.
source: human
selector: {role: edge}
strata: [proxy_version]
consumers: [{service: quota-check, tier: 1}]
guards:
  schema_inline: '{"type":"object","required":["policies"],"properties":{"policies":{"type":"array","items":{"type":"object","required":["id","region","limit"],"properties":{"region":{"type":"string","minLength":1}}}}}}'
plan: {profile: medium}
` + checksYAML,
	},
}

func rules(enabled bool) []byte {
	return marshal(services.Rules{Rules: []services.Rule{{ID: "internal-test", Type: "execute", Enabled: enabled}, {ID: "sqli", Type: "block", Enabled: true}}})
}

func policies(region *string) []byte {
	return marshal(services.Policies{Policies: []services.Policy{{ID: "default", Region: ptr("us"), Limit: 100}, {ID: "burst", Region: region, Limit: 500}}})
}

type Options struct {
	Fleet     int
	PerSecond int // requests per server
	Window    time.Duration
	TimeScale float64
	Seed      uint64
	Metrics   *Swap
}

// Swap is the /metrics page of whichever fleet is running now.
type Swap struct {
	current atomic.Pointer[services.Fleet]
}

func (s *Swap) Set(f *services.Fleet) { s.current.Store(f) }

func (s *Swap) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f := s.current.Load(); f != nil {
		f.ServeHTTP(w, r)
	}
}

const trial = 3 * time.Second

// Run plays one outage in one mode.
func Run(ctx context.Context, env harness.Env, rp Replay, mode Mode, o Options) (Result, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	res := Result{Replay: rp.Name, Mode: mode, Fleet: o.Fleet, WindowSec: o.Window.Seconds(), TimeScale: o.TimeScale, MeasuredUnix: time.Now().Unix()}

	flags := []string{"--time-scale", fmt.Sprint(o.TimeScale), "--trial", trial.String(), "--lost-after", "8s", "--dispatch-timeout", "15s"}
	if mode == GuardsOff || mode == NoStrata {
		flags = append(flags, "--unsafe-guards-off")
	}
	if mode == NoStrata {
		flags = append(flags, "--unsafe-strata-off")
	}
	c, err := harness.Start(ctx, env, 2, flags...)
	if err != nil {
		return res, err
	}
	defer c.Stop()

	fleet := &services.Fleet{}
	o.Metrics.Set(fleet)
	old := int(rp.OldShare*float64(o.Fleet) + 0.5)
	for i := range o.Fleet {
		version := "v2"
		if i < old {
			version = "v1"
		}
		id := fmt.Sprintf("%s-%03d", c.RunID, i)
		labels := map[string]string{"role": "edge", "proxy_version": version}
		p, err := services.NewProcess(id, labels, c.AgentRoot(id), "prod", rp.Key, func() services.App { return rp.NewApp(version) }, rp.IsBad)
		if err != nil {
			return res, err
		}
		fleet.Add(p)
		p.Start()
		defer p.Stop()
		if mode == PushAll {
			continue
		}
		cfg, err := c.AgentConfig(id, labels)
		if err != nil {
			return res, err
		}
		c.RunAgent(cfg, &agent.HTTPApp{HealthURL: p.URL("/healthz"), ReloadURL: p.URL("/tidegate/reload"), Client: &http.Client{}})
	}

	// The baseline has no control plane in the path: a script writes the file
	// on every server and reloads it.
	push := func(content []byte) error {
		for _, p := range fleet.Processes {
			dir := filepath.Join(c.AgentRoot(p.ID), "prod", agent.DirName(rp.Key))
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dir, "current.tmp"), content, 0o644); err != nil {
				return err
			}
			if err := os.Rename(filepath.Join(dir, "current.tmp"), filepath.Join(dir, "current")); err != nil {
				return err
			}
		}
		for _, p := range fleet.Processes {
			go func() {
				resp, err := http.Post(p.URL("/tidegate/reload?key="+rp.Key), "", nil)
				if err == nil {
					resp.Body.Close()
				}
			}()
		}
		return nil
	}
	if mode == PushAll {
		if err := push(rp.Good(0)); err != nil {
			return res, err
		}
	} else {
		if err := c.WaitOnline(ctx, o.Fleet); err != nil {
			return res, err
		}
		if err := c.PutKey(ctx, rp.KeyYAML, rp.Key, rp.Good(0)); err != nil {
			return res, err
		}
		if err := harness.Until(ctx, 30*time.Second, "first version everywhere", func() (bool, error) { return deployed(c, fleet, rp.Key), nil }); err != nil {
			return res, err
		}
	}

	load := &services.Load{}
	loadCtx, stopLoad := context.WithCancel(ctx)
	loadDone := make(chan struct{})
	go func() { defer close(loadDone); load.Run(loadCtx, fleet, o.PerSecond) }()
	defer func() { stopLoad(); <-loadDone }()
	// Quiet traffic first: the last wave is compared with it.
	if err := sleep(ctx, 15*time.Second); err != nil {
		return res, err
	}

	publish := func(content []byte) error {
		res.Published++
		if mode == PushAll {
			return push(content)
		}
		_, err := c.Publish(ctx, rp.Key, content)
		return err
	}
	sent0, failed0, silent0 := load.Sent.Load(), load.Failed.Load(), load.Silent.Load()
	end := time.Now().Add(o.Window)
	if rp.Generator == 0 {
		if err := publish(rp.Bad(1)); err != nil {
			return res, err
		}
	} else {
		// The same seed gives every mode the same sequence of files. The first
		// one is bad, so that the measured window starts with the incident.
		rng := rand.New(rand.NewPCG(o.Seed, 1))
		for n := 1; time.Now().Before(end.Add(-rp.Generator)); n++ {
			content := rp.Good(n)
			if n == 1 || rng.IntN(2) == 0 {
				content = rp.Bad(n)
			}
			if err := publish(content); err != nil {
				return res, err
			}
			if err := sleep(ctx, rp.Generator); err != nil {
				return res, err
			}
		}
	}
	if err := sleep(ctx, time.Until(end)); err != nil {
		return res, err
	}
	res.Requests, res.Failed, res.Silent = load.Sent.Load()-sent0, load.Failed.Load()-failed0, load.Silent.Load()-silent0

	var first, last time.Time
	res.Recovered = true
	for _, p := range fleet.Processes {
		e := p.Exposure()
		res.Crashes += e.Crashes
		if !e.Exposed {
			continue
		}
		res.Exposed++
		res.Recovered = res.Recovered && e.Recovered
		if first.IsZero() || e.From.Before(first) {
			first = e.From
		}
		if e.To.After(last) {
			last = e.To
		}
	}
	if res.Recovered && res.Exposed > 0 {
		res.RecoverySec = last.Sub(first).Seconds()
	}
	if mode != PushAll {
		if err := explain(ctx, c, rp.Key, &res); err != nil {
			return res, err
		}
	}
	return res, nil
}

func explain(ctx context.Context, c *harness.Cluster, key string, res *Result) error {
	k, err := c.Key(ctx, key)
	if err != nil {
		return err
	}
	res.Frozen = k.FrozenReason != ""
	list, err := c.Store.ListRollouts(ctx, "prod", key, 100)
	if err != nil {
		return err
	}
	counts := map[string]int{}
	for i := len(list) - 1; i >= 0; i-- {
		r := list[i]
		counts[string(r.State)]++
		if res.CaughtBy == "" && (r.State == "REJECTED" || r.State == "ROLLED_BACK" || r.State == "ROLLING_BACK" || r.State == "PAUSED") {
			res.CaughtBy = fmt.Sprintf("%s (wave %d of %d): %s", r.State, r.CurrentWave, r.Waves, r.Reason)
		}
	}
	b, _ := json.Marshal(counts)
	res.FinalStates = string(b)
	return nil
}

func deployed(c *harness.Cluster, f *services.Fleet, key string) bool {
	for _, p := range f.Processes {
		// lkg appears once the first version passed its trial and was confirmed.
		if _, err := os.Readlink(filepath.Join(c.AgentRoot(p.ID), "prod", agent.DirName(key), "lkg")); err != nil {
			return false
		}
	}
	return true
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
