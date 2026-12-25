package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"tidegate/sim/replays"
	"tidegate/sim/services"
)

// serve runs one demo service the way a real one runs: alone in a process that
// dies when the service panics, and that systemd starts again.
func serve(ctx context.Context, c *common, fs *flag.FlagSet, args []string) error {
	instance := fs.String("instance", "", "name of this server")
	app := fs.String("app", "bot-features", "service of this replay")
	software := fs.String("software", "v2", "version of the service, v1 or v2")
	root := fs.String("root", "/var/lib/tidegate/config", "the agent's --dir")
	listen := fs.String("listen", "127.0.0.1:9101", "traffic, health and reload")
	rps := fs.Int("self-load", 0, "requests per second this process sends to itself")
	pos, err := begin(ctx, fs, args) // also serves /metrics on --metrics-addr
	if err != nil {
		return err
	}
	if len(pos) != 0 || *instance == "" {
		return fmt.Errorf("--instance is required and there are no arguments, got %q", pos)
	}
	for _, rp := range replays.All {
		if rp.Name != *app {
			continue
		}
		p, err := services.NewProcess(*instance, nil, *root, "prod", rp.Key, func() services.App { return rp.NewApp(*software) }, rp.IsBad)
		if err != nil {
			return err
		}
		p.Listen(*listen)
		p.Exit = func() {
			fmt.Fprintln(os.Stderr, "crashed on this config")
			os.Exit(2)
		}
		f := &services.Fleet{}
		f.Add(p)
		p.Start()
		defer p.Stop()
		c.metrics.Set(f)
		if *rps > 0 {
			(&services.Load{}).Run(ctx, f, *rps)
		}
		<-ctx.Done()
		return nil
	}
	return fmt.Errorf("unknown app %q", *app)
}
