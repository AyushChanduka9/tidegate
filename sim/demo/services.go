package demo

import (
	"fmt"
	"strings"

	"tidegate/sim/replays"
	"tidegate/sim/services"
)

// Service is one kind of server in the demo fleet and the key it reads.
type Service struct {
	Role    string
	Size    int
	Old     float64 // share of servers on software version v1
	Key     string
	KeyYAML string
	Good    []byte
	NewApp  func(labels map[string]string) services.App
}

const errorRate = `
checks:
  - {name: error-rate, type: ratio, bad: 'http_requests_total{code=~"5.."}', total: 'http_requests_total', min_requests: 100, max_abs_increase: 0.01, alpha: 0.01}
`

// Services returns the whole fleet. Three services replay a public outage, the
// other three fail in ways those outages do not cover.
func Services() ([]Service, error) {
	db := &services.SharedDB{}
	out := []Service{
		{Role: "search", Size: 24, Key: "search/ranking",
			Good:   []byte(`{"rerank_depth":50,"full_scan":false}`),
			NewApp: func(map[string]string) services.App { return &services.SearchService{Shared: db} },
			KeyYAML: `
key: search/ranking
env: prod
owner: discovery-team
description: How many results product search reranks.
selector: {role: search}
strata: [region]
consumers: [{service: search, tier: 3}]
guards:
  schema_inline: '{"type":"object","required":["rerank_depth","full_scan"],"properties":{"rerank_depth":{"type":"integer","minimum":1,"maximum":5000},"full_scan":{"type":"boolean"}}}'
plan: {profile: auto}
` + errorRate + `  - {name: p99-latency, type: quantile, histogram: http_request_duration_seconds, quantile: 0.99, max_ratio: 2, min_requests: 100}
`},
		{Role: "checkout", Size: 24, Key: "payments/routes",
			Good:   []byte(`{"routes":{"ap":"swiftpay","eu":"cardlane","us":"cardlane"}}`),
			NewApp: func(l map[string]string) services.App { return &services.CheckoutService{Region: l["region"]} },
			KeyYAML: `
key: payments/routes
env: prod
owner: payments-team
description: Which provider takes payments in each region.
selector: {role: checkout}
strata: [region]
consumers: [{service: checkout, tier: 1}]
guards:
  schema_inline: '{"type":"object","required":["routes"],"properties":{"routes":{"type":"object","required":["ap","eu","us"],"additionalProperties":{"type":"string","minLength":1}}}}'
plan: {profile: medium}
` + errorRate},
		{Role: "cache", Size: 20, Key: "edge/cache-rules",
			Good:   []byte(`{"rules":[{"path":"/static","ttl_seconds":3600},{"path":"/api","ttl_seconds":5}]}`),
			NewApp: func(map[string]string) services.App { return &services.CacheService{} },
			KeyYAML: `
key: edge/cache-rules
env: prod
owner: edge-team
description: How long the edge keeps each path.
selector: {role: cache}
strata: [region]
consumers: [{service: edge-cache, tier: 2}]
guards:
  schema_inline: '{"type":"object","required":["rules"],"properties":{"rules":{"type":"array","minItems":1,"items":{"type":"object","required":["path","ttl_seconds"],"properties":{"ttl_seconds":{"type":"integer"}}}}}}'
plan: {profile: auto}
` + errorRate},
	}
	for _, r := range []struct {
		replay, role string
		size         int
	}{{"bot-features", "bots", 40}, {"killswitch", "waf", 40}, {"blank-policy", "quota", 16}} {
		rp, err := find(r.replay)
		if err != nil {
			return nil, err
		}
		out = append(out, Service{Role: r.role, Size: r.size, Old: rp.OldShare, Key: rp.Key, Good: rp.Good(0),
			// The emergency plan bakes for 3 seconds here, too short for 200 requests.
			KeyYAML: strings.NewReplacer("{role: edge}", "{role: "+r.role+"}", "min_requests: 200", "min_requests: 50").Replace(rp.KeyYAML),
			NewApp:  func(l map[string]string) services.App { return rp.NewApp(l["proxy_version"]) }})
	}
	return out, nil
}

func find(name string) (replays.Replay, error) {
	for _, r := range replays.All {
		if r.Name == name {
			return r, nil
		}
	}
	return replays.Replay{}, fmt.Errorf("no replay %q", name)
}

// region spreads servers over three regions, most of them in eu and us.
func region(i int) string { return []string{"eu", "us", "eu", "us", "ap"}[i%5] }
