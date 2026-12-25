// Package services holds small programs that fail the way public postmortems
// describe, and a supervisor that restarts them like systemd would. They are
// written for this project; no code is taken from the affected companies.
package services

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"time"
)

// App is the inside of one server process. Both methods may panic, which kills
// the process.
type App interface {
	Load(config []byte) error
	Serve() Response
}

type Response struct {
	Code  int
	Score string // bot score bucket: "0" or "1-99"; empty when the app has none
	// Background marks failures that are part of normal noise, so a replay can
	// tell them from the ones its bad config caused.
	Background bool
	Latency    time.Duration
}

const noise = 0.001 // share of requests that fail on any day

func ok(score string) Response {
	r := Response{Code: http.StatusOK, Score: score, Latency: time.Duration(1+rand.IntN(4)) * time.Millisecond}
	if rand.Float64() < noise {
		r.Code, r.Background = http.StatusBadGateway, true
	}
	return r
}

// BotProxy imitates Cloudflare, 18 November 2025. The proxy preallocates room
// for 200 features. Version v2 panics above that. Version v1 stays up, fails to
// load the module and then scores every request as a bot.
type BotProxy struct {
	Version string
	broken  bool
}

const featureLimit = 200

type BotFeatures struct {
	Features []BotFeature `json:"features"`
}
type BotFeature struct {
	Name   string  `json:"name"`
	Weight float64 `json:"weight"`
}

func (p *BotProxy) Load(config []byte) error {
	var c BotFeatures
	if err := json.Unmarshal(config, &c); err != nil {
		return err
	}
	if len(c.Features) > featureLimit {
		if p.Version == "v2" {
			panic(fmt.Sprintf("%d features do not fit into %d slots", len(c.Features), featureLimit))
		}
		p.broken = true // logged somewhere, returned to nobody
		return nil
	}
	p.broken = false
	return nil
}

func (p *BotProxy) Serve() Response {
	if p.broken {
		return ok("0")
	}
	if rand.Float64() < 0.02 { // real bots
		r := ok("0")
		r.Background = true
		return r
	}
	return ok("1-99")
}

// RulesProxy imitates Cloudflare, 5 December 2025. Skipping a rule of type
// "execute" leaves its result empty. Version v1 reads that result anyway and
// answers 500. The process itself stays healthy.
type RulesProxy struct {
	Version string
	rules   []Rule
}

type Rules struct {
	Rules []Rule `json:"rules"`
}
type Rule struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Enabled bool   `json:"enabled"`
}

func (p *RulesProxy) Load(config []byte) error {
	var c Rules
	if err := json.Unmarshal(config, &c); err != nil {
		return err
	}
	p.rules = c.Rules
	return nil
}

func (p *RulesProxy) Serve() Response {
	for _, r := range p.rules {
		if r.Type == "execute" && !r.Enabled && p.Version == "v1" {
			return Response{Code: http.StatusInternalServerError, Latency: time.Millisecond}
		}
	}
	return ok("")
}

// QuotaService imitates Google Cloud, 12 June 2025: a policy with blank fields
// crashes the process while it loads.
type QuotaService struct{ policies map[string]*Policy }

type Policies struct {
	Policies []Policy `json:"policies"`
}
type Policy struct {
	ID     string  `json:"id"`
	Region *string `json:"region"`
	Limit  int     `json:"limit"`
}

func (q *QuotaService) Load(config []byte) error {
	var c Policies
	if err := json.Unmarshal(config, &c); err != nil {
		return err
	}
	q.policies = map[string]*Policy{}
	for _, p := range c.Policies {
		q.policies[*p.Region+"/"+p.ID] = &p // blank region: nil pointer
	}
	return nil
}

func (q *QuotaService) Serve() Response {
	if len(q.policies) == 0 {
		return Response{Code: http.StatusServiceUnavailable}
	}
	return ok("")
}

// Idle has no config of its own. It stands for servers in fan-out benchmarks.
type Idle struct{}

func (Idle) Load([]byte) error { return nil }
func (Idle) Serve() Response   { return ok("") }
