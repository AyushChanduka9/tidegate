// Command tidegate-sim replays outages and measures Tidegate. Every number in
// the README comes from one of its commands.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"tidegate/sim/harness"
	"tidegate/sim/replays"
)

const usage = `tidegate-sim COMMAND [flags]

  replay NAME|all   play an outage in every mode and record the results
  false-alarms      roll out harmless changes and count how many are stopped
  fanout            deliver to many agents, then restart the control plane
  failover          kill the replica that drives a rollout, again and again
  faults            take away Prometheus, Postgres and the control plane
  stampede          restart many servers against one small datastore
  risk              measure the risk score on 100 labelled changes
  report            write the recorded results into README.md
  fleet             keep a demo fleet running beside a control plane
  serve             run one demo service as an ordinary process (AWS, systemd)
`

type common struct {
	env     harness.Env
	metrics *replays.Swap
	out     string
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := run(ctx)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "tidegate-sim:", err)
		os.Exit(1)
	}
}

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func run(ctx context.Context) error {
	if len(os.Args) < 2 {
		fmt.Print(usage)
		return nil
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	self, _ := os.Executable()
	c := common{metrics: &replays.Swap{}}
	fs.StringVar(&c.env.DSN, "dsn", env("TIDEGATE_SIM_DSN", "postgres://tidegate:tidegate@postgres:5432/tidegate"), "Postgres user that may create databases")
	fs.StringVar(&c.env.Prometheus, "prometheus", env("TIDEGATE_PROMETHEUS", "http://prometheus:9090"), "Prometheus that scrapes this program")
	fs.StringVar(&c.env.Tidegated, "tidegated", filepath.Join(filepath.Dir(self), "tidegated"), "control plane binary")
	fs.StringVar(&c.env.Work, "work", env("TIDEGATE_SIM_WORK", filepath.Join(os.TempDir(), "tidegate-sim")), "scratch directory")
	fs.StringVar(&c.out, "out", "bench/results", "where results are written")
	listen := fs.String("metrics-addr", ":9100", "where Prometheus scrapes the simulated services")
	logFile := fs.String("log", "", "file for the control plane's logs (default: discard)")

	commands := map[string]func(context.Context, *common, *flag.FlagSet, []string) error{
		"replay": replayCommand, "false-alarms": falseAlarms, "fanout": fanOut, "failover": failover, "faults": faults,
		"stampede": stampede, "risk": riskCommand, "report": reportCommand, "fleet": fleet, "serve": serve}
	f := commands[cmd]
	if f == nil {
		return fmt.Errorf("unknown command %q\n\n%s", cmd, usage)
	}
	// Each command adds its own flags, parses them, then starts.
	c.env.LogTo = io.Discard
	start := func() error {
		if *logFile != "" {
			l, err := os.Create(*logFile)
			if err != nil {
				return err
			}
			c.env.LogTo = l
		}
		go func() { fmt.Fprintln(os.Stderr, "metrics:", http.ListenAndServe(*listen, c.metrics)) }()
		return nil
	}
	fs.Usage = func() { fmt.Print(usage); fs.PrintDefaults() }
	return f(context.WithValue(ctx, startKey{}, start), &c, fs, os.Args[2:])
}

type startKey struct{}

// begin parses flags around positional arguments and starts shared services.
func begin(ctx context.Context, fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if args = fs.Args(); len(args) == 0 {
			break
		}
		pos, args = append(pos, args[0]), args[1:]
	}
	return pos, ctx.Value(startKey{}).(func() error)()
}

func (c *common) save(name string, v any) error {
	if err := os.MkdirAll(c.out, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(c.out, name+".json"), append(b, '\n'), 0o644)
}

func replayCommand(ctx context.Context, c *common, fs *flag.FlagSet, args []string) error {
	o := replays.Options{Metrics: c.metrics}
	fs.IntVar(&o.Fleet, "fleet", 40, "servers")
	fs.IntVar(&o.PerSecond, "rps", 50, "requests per second and server")
	fs.DurationVar(&o.Window, "window", time.Minute, "how long the incident is observed")
	fs.Float64Var(&o.TimeScale, "time-scale", 0.05, "multiplies bake times")
	fs.Uint64Var(&o.Seed, "seed", 18, "order of good and bad generated files")
	only := fs.String("mode", "", "run only modes whose name contains this")
	expect := fs.Bool("check", false, "fail unless Tidegate limits the exposure as designed (for CI)")
	pos, err := begin(ctx, fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("which replay? one of all, bot-features, bot-features-v1, killswitch, blank-policy")
	}
	found := false
	for _, rp := range replays.All {
		if pos[0] != "all" && pos[0] != rp.Name {
			continue
		}
		found = true
		fmt.Printf("\n%s\n", rp.Title)
		var results []replays.Result
		for _, m := range rp.Modes {
			if !strings.Contains(string(m), *only) {
				continue
			}
			r, err := replays.Run(ctx, c.env, rp, m, o)
			if err != nil {
				return fmt.Errorf("%s, %s: %w", rp.Name, m, err)
			}
			recovery := "did not recover in the window"
			if r.Recovered {
				recovery = fmt.Sprintf("recovered in %.1fs", r.RecoverySec)
			}
			if r.Exposed == 0 {
				recovery = "nothing to recover from"
			}
			fmt.Printf("  %-32s exposed %d/%d  failed %d  wrong %d  of %d requests  %s\n", m, r.Exposed, r.Fleet, r.Failed, r.Silent, r.Requests, recovery)
			if r.CaughtBy != "" {
				fmt.Printf("  %-32s %s  frozen=%v\n", "", strings.ReplaceAll(r.CaughtBy, "\n", "; "), r.Frozen)
			}
			results = append(results, r)
			if *expect && m != replays.PushAll && m != replays.NoStrata && (r.Exposed > 4 || !r.Recovered) {
				return fmt.Errorf("%s, %s: exposed %d servers, recovered=%v", rp.Name, m, r.Exposed, r.Recovered)
			}
		}
		if *only == "" && !*expect {
			if err := c.save("replay-"+rp.Name, results); err != nil {
				return err
			}
		}
	}
	if !found {
		return fmt.Errorf("unknown replay %q", pos[0])
	}
	return nil
}
