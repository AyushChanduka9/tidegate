package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"tidegate/gen/tidegate/v1/tidegatev1connect"
	"tidegate/internal/review"
	"tidegate/sim/bench"
	"tidegate/sim/demo"
	"tidegate/sim/evalset"
	"tidegate/sim/report"
)

func falseAlarms(ctx context.Context, c *common, fs *flag.FlagSet, args []string) error {
	rollouts := fs.Int("rollouts", 120, "harmless rollouts")
	keys := fs.Int("keys", 12, "keys that roll out at the same time")
	size := fs.Int("fleet", 40, "servers")
	rps := fs.Int("rps", 50, "requests per second and server")
	if _, err := begin(ctx, fs, args); err != nil {
		return err
	}
	r, err := bench.RunFalseAlarms(ctx, c.env, c.metrics, *rollouts, *keys, *size, *rps)
	if err != nil {
		return err
	}
	fmt.Printf("%d rollouts, %d completed, %d stopped; %d of %d single evaluations said FAIL\n", r.Rollouts, r.Completed, r.FalseAlarms, r.Failing, r.Evaluations)
	for _, why := range r.Reasons {
		fmt.Println("  stopped:", why)
	}
	return c.save("false-alarms", r)
}

func fanOut(ctx context.Context, c *common, fs *flag.FlagSet, args []string) error {
	agents := fs.Int("agents", 1000, "agents, each with its own certificate and connection")
	if _, err := begin(ctx, fs, args); err != nil {
		return err
	}
	bench.Tmpfs(c.env.Work)
	var r bench.FanOut
	for _, jitter := range []bool{true, false} {
		if err := bench.RunFanOut(ctx, c.env, *agents, jitter, &r); err != nil {
			return err
		}
	}
	fmt.Printf("%d agents: p50 %.0f ms, p99 %.0f ms, slowest %.0f ms\n", r.Agents, r.P50Ms, r.P99Ms, r.MaxMs)
	for _, x := range r.Reconnect {
		fmt.Printf("  reconnect, %s: all back after %.1f s, %.0f attempts, %.0f refused\n", x.Backoff, x.AllBackSec, x.Attempts, x.Rejected)
	}
	return c.save("fanout", r)
}

func failover(ctx context.Context, c *common, fs *flag.FlagSet, args []string) error {
	runs := fs.Int("runs", 10, "rollouts, each with one killed replica")
	if _, err := begin(ctx, fs, args); err != nil {
		return err
	}
	r, err := bench.RunFailover(ctx, c.env, *runs)
	if err != nil {
		return err
	}
	fmt.Printf("%d kills: takeover p50 %.1f s, slowest %.1f s; %d rollouts skipped or repeated a wave, %d did not complete\n", r.Runs, r.P50Sec, r.MaxSec, r.WavesSkipped, r.Unfinished)
	return c.save("failover", r)
}

func faults(ctx context.Context, c *common, fs *flag.FlagSet, args []string) error {
	if _, err := begin(ctx, fs, args); err != nil {
		return err
	}
	rs, err := bench.RunFaults(ctx, c.env, c.metrics)
	if err != nil {
		return err
	}
	ok := true
	for _, r := range rs {
		fmt.Printf("%s\n  expected: %s\n  observed: %s\n  ok: %v\n", r.Name, r.Expected, r.Observed, r.OK)
		ok = ok && r.OK
	}
	if err := c.save("faults", rs); err != nil {
		return err
	}
	if !ok {
		return errors.New("a fault was not handled as designed")
	}
	return nil
}

func stampede(ctx context.Context, c *common, fs *flag.FlagSet, args []string) error {
	servers := fs.Int("servers", 2000, "servers that restart at the same moment")
	capacity := fs.Int("capacity", 200, "reads per second the datastore can serve")
	limit := fs.Duration("limit", 2*time.Minute, "give up after this long")
	if _, err := begin(ctx, fs, args); err != nil {
		return err
	}
	var rs []bench.Stampede
	for _, jitter := range []bool{false, true} {
		r := bench.RunStampede(ctx, *servers, *capacity, jitter, *limit)
		fmt.Printf("%-12s all up after %.1f s, %d reads, at most %d in 100 ms\n", r.Retry, r.AllUpSec, r.Reads, r.PeakRPS100ms)
		rs = append(rs, r)
	}
	return c.save("stampede", rs)
}

func riskCommand(ctx context.Context, c *common, fs *flag.FlagSet, args []string) error {
	reviewer := fs.String("reviewer", "off", "off or claude; claude makes 100 paid API calls")
	if _, err := begin(ctx, fs, args); err != nil {
		return err
	}
	var rv review.Reviewer
	switch *reviewer {
	case "off":
	case "claude":
		rv = review.NewClaude()
	default:
		return fmt.Errorf("--reviewer %q: want off or claude", *reviewer)
	}
	r, err := evalset.Run(ctx, rv)
	if err != nil {
		return err
	}
	show := func(name string, q evalset.Quality) {
		fmt.Printf("%-12s %.1f of %d harmful changes in the riskiest 20%%; above a harmless one: %.0f%% of all pairs, %.0f%% on the same key\n", name, q.InTop, r.Harmful, 100*q.Overall, 100*q.SameKey)
	}
	show("plain score", r.Plain)
	if r.Reviewed != nil {
		show("with review", *r.Reviewed)
		if r.ReviewErrors == r.Cases {
			return errors.New("every review failed, nothing is saved: " + r.Rows[0].ReviewError)
		}
	}
	return c.save("risk", r)
}

func reportCommand(ctx context.Context, c *common, fs *flag.FlagSet, args []string) error {
	readme := fs.String("readme", "README.md", "file to update")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return report.Update(*readme, c.out)
}

type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

func fleet(ctx context.Context, c *common, fs *flag.FlagSet, args []string) error {
	admin := fs.String("url", env("TIDEGATE_URL", "http://localhost:8080"), "control plane API")
	servers := fs.String("servers", env("TIDEGATE_SERVERS", "https://localhost:7443"), "control plane URLs for agents, separated by commas")
	o := demo.Options{Metrics: c.metrics, Log: slog.New(slog.NewTextHandler(os.Stderr, nil))}
	fs.StringVar(&o.PKI, "pki", env("TIDEGATE_PKI", "./dev/pki"), "directory written by tg pki init")
	fs.IntVar(&o.RPS, "rps", 25, "requests per second and server")
	if _, err := begin(ctx, fs, args); err != nil {
		return err
	}
	o.Root = c.env.Work
	o.Servers = strings.Split(*servers, ",")
	o.Admin = tidegatev1connect.NewAdminServiceClient(&http.Client{Transport: bearer(os.Getenv("TIDEGATE_TOKEN"))}, *admin)
	return demo.Run(ctx, o)
}
