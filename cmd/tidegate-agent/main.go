// Command tidegate-agent runs beside an application on every server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"tidegate/internal/agent"
	"tidegate/internal/pki"
	"tidegate/internal/signing"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := run(ctx, log)
	stop()
	if err != nil {
		log.Error("tidegate-agent stopped", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger) error {
	cfg := agent.Config{Labels: map[string]string{}}
	app := &agent.HTTPApp{Client: &http.Client{}}
	flag.StringVar(&cfg.InstanceID, "instance", "", "instance ID, as in the certificate")
	flag.StringVar(&cfg.Env, "env", "prod", "environment, as in the certificate")
	flag.StringVar(&cfg.Root, "dir", "/var/lib/tidegate", "where config and state are kept")
	servers := flag.String("servers", "https://localhost:7443", "control plane URLs, separated by commas")
	flag.Func("label", "name=value, can be repeated", func(s string) error {
		k, v, ok := strings.Cut(s, "=")
		if !ok || k == "" {
			return errors.New("want name=value")
		}
		cfg.Labels[k] = v
		return nil
	})
	flag.StringVar(&app.HealthURL, "health-url", "", "probed while a version is not confirmed yet")
	flag.StringVar(&app.ReloadURL, "reload-url", "", "POSTed after a change")
	flag.StringVar(&app.PIDFile, "reload-pidfile", "", "send SIGHUP to this process after a change, when there is no reload URL")
	flag.DurationVar(&cfg.ProbeInterval, "probe-interval", time.Second, "time between health probes")
	flag.IntVar(&cfg.FailThreshold, "fail-threshold", 3, "failed probes in a row that cause a revert")
	flag.DurationVar(&cfg.StartupGrace, "startup-grace", 10*time.Second, "wait for the control plane after a restart before using the last known good version")
	flag.DurationVar(&cfg.Heartbeat, "heartbeat", 5*time.Second, "time between heartbeats")
	pkiDir := flag.String("pki", "/etc/tidegate", "directory with ca.pem, agent.pem, agent-key.pem and verify-key.pem")
	flag.Parse()

	if cfg.InstanceID == "" {
		return errors.New("--instance is required")
	}
	cfg.Servers = strings.Split(*servers, ",")
	if app.HealthURL == "" {
		log.Warn("no --health-url: a version that breaks the application can only be caught by the control plane")
	}
	read := func(name string) []byte {
		b, err := os.ReadFile(*pkiDir + "/" + name)
		if err != nil {
			log.Error("read", "file", name, "err", err)
		}
		return b
	}
	tlsCfg, err := pki.ClientTLS(read("ca.pem"), pki.Pair{CertPEM: read("agent.pem"), KeyPEM: read("agent-key.pem")})
	if err != nil {
		return err
	}
	cfg.TLS = tlsCfg
	if cfg.VerifyKey, err = signing.ParsePublic(read("verify-key.pem")); err != nil {
		return fmt.Errorf("verify-key.pem: %w", err)
	}
	return agent.New(cfg, app, log).Run(ctx)
}
