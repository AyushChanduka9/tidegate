// Command tidegated is the control plane.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"connectrpc.com/connect"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"tidegate/gen/tidegate/v1/tidegatev1connect"
	"tidegate/internal/api"
	"tidegate/internal/backoff"
	"tidegate/internal/blob"
	"tidegate/internal/engine"
	"tidegate/internal/judge"
	"tidegate/internal/pki"
	"tidegate/internal/review"
	"tidegate/internal/signing"
	"tidegate/internal/store"
	"tidegate/internal/stream"
	"tidegate/web"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := run(ctx, log)
	stop()
	if err != nil {
		log.Error("tidegated stopped", "err", err)
		os.Exit(1)
	}
}

// env gives flags a default from the environment, which is how containers are
// configured and how secrets stay out of process listings.
func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func run(ctx context.Context, log *slog.Logger) error {
	host, _ := os.Hostname()
	cfg := engine.DefaultConfig(host)
	flag.StringVar(&cfg.Name, "name", env("TIDEGATE_NAME", host), "replica name, must be unique")
	flag.Float64Var(&cfg.TimeScale, "time-scale", 1, "multiplies bake times and evaluation intervals, for demos and tests")
	flag.DurationVar(&cfg.DispatchTimeout, "dispatch-timeout", cfg.DispatchTimeout, "how long an instance may take to report")
	flag.DurationVar(&cfg.LostAfter, "lost-after", cfg.LostAfter, "silence before an instance counts as lost")
	flag.DurationVar(&cfg.LeaseTTL, "lease-ttl", cfg.LeaseTTL, "how long the driver lease lasts without renewal")
	flag.BoolVar(&cfg.GuardsOff, "unsafe-guards-off", false, "skip guards (outage replays only)")
	flag.BoolVar(&cfg.StrataOff, "unsafe-strata-off", false, "ignore strata (outage replays only)")
	dsn := flag.String("dsn", env("TIDEGATE_DSN", ""), "Postgres connection string")
	blobURL := flag.String("blobs", env("TIDEGATE_BLOBS", "./dev/blobs"), "directory or s3://bucket/prefix")
	promURL := flag.String("prometheus", env("TIDEGATE_PROMETHEUS", "http://localhost:9090"), "Prometheus base URL")
	agentAddr := flag.String("agent-addr", env("TIDEGATE_AGENT_ADDR", ":7443"), "mTLS listener for agents")
	adminAddr := flag.String("admin-addr", env("TIDEGATE_ADMIN_ADDR", ":8080"), "API, dashboard and /metrics")
	pkiDir := flag.String("pki", env("TIDEGATE_PKI", "./dev/pki"), "directory with ca.pem, server.pem, server-key.pem and signing-key.pem")
	trial := flag.Duration("trial", 30*time.Second, "how long an agent watches a new version before reporting APPLIED")
	perSecond := flag.Float64("max-new-streams", 200, "new agent streams accepted per second")
	reviewer := flag.String("reviewer", env("TIDEGATE_REVIEWER", "off"), "off or claude")
	demo := flag.String("demo", env("TIDEGATE_DEMO", ""), "JSON file with scenarios and sign-ins for the dashboard; anyone who can open the dashboard can read it")
	flag.Parse()

	if *dsn == "" {
		return errors.New("--dsn or TIDEGATE_DSN is required")
	}
	if cfg.TimeScale <= 0 {
		return errors.New("--time-scale must be above 0")
	}
	log = log.With("replica", cfg.Name)

	// Each secret can come from a variable (Secrets Manager injects those) or a file.
	file := func(variable, name string) ([]byte, error) {
		if v := os.Getenv(variable); v != "" {
			return []byte(v), nil
		}
		return os.ReadFile(*pkiDir + "/" + name)
	}
	ca, err1 := file("TIDEGATE_CA_PEM", "ca.pem")
	cert, err2 := file("TIDEGATE_SERVER_CERT_PEM", "server.pem")
	key, err3 := file("TIDEGATE_SERVER_KEY_PEM", "server-key.pem")
	signPEM, err4 := file("TIDEGATE_SIGNING_KEY_PEM", "signing-key.pem")
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return err
	}
	tlsCfg, err := pki.ServerTLS(ca, pki.Pair{CertPEM: cert, KeyPEM: key})
	if err != nil {
		return err
	}
	signKey, err := signing.ParsePrivate(signPEM)
	if err != nil {
		return err
	}

	st, err := store.Open(ctx, *dsn)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := retry(ctx, 30*time.Second, func() error { return st.Migrate(ctx) }); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if err := putTokens(ctx, st, os.Getenv("TIDEGATE_TOKENS")); err != nil {
		return err
	}
	blobs, err := blob.Open(ctx, *blobURL)
	if err != nil {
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

	eng := engine.New(cfg, st, blobs, judge.NewPrometheus(*promURL), rv, log)
	hub := stream.NewHub(st, blobs, *perSecond, *trial, log)
	srv := &api.Server{Store: st, Blobs: blobs, Engine: eng, Key: signKey, Log: log}

	admin := http.NewServeMux()
	admin.Handle(tidegatev1connect.NewAdminServiceHandler(srv, connect.WithInterceptors(srv.Auth()), connect.WithReadMaxBytes(api.MaxContent*2)))
	admin.Handle("/metrics", promhttp.Handler())
	admin.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		c, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := st.Ping(c); err != nil {
			http.Error(w, "database unreachable", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	// Without --demo this is a 404, and the dashboard shows no demo features.
	admin.HandleFunc("/demo.json", func(w http.ResponseWriter, r *http.Request) {
		if *demo == "" {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, *demo)
	})
	admin.Handle("/", web.Handler())

	base := func(net.Listener) context.Context { return ctx } // ends streams on shutdown
	servers := []*http.Server{
		{Addr: *agentAddr, Handler: hub.Handler(), TLSConfig: tlsCfg, BaseContext: base, ReadHeaderTimeout: 10 * time.Second,
			// A dead server's stream is noticed within seconds, not after TCP gives up.
			HTTP2: &http.HTTP2Config{SendPingTimeout: 10 * time.Second, PingTimeout: 5 * time.Second}},
		{Addr: *adminAddr, Handler: admin, BaseContext: base, ReadHeaderTimeout: 10 * time.Second},
	}
	failed := make(chan error, len(servers))
	for _, s := range servers {
		go func() {
			if s.TLSConfig != nil {
				failed <- s.ListenAndServeTLS("", "")
			} else {
				failed <- s.ListenAndServe()
			}
		}()
	}

	var wg sync.WaitGroup
	wg.Go(func() { eng.Run(ctx) })
	wg.Go(func() { hub.Run(ctx) })
	wg.Go(func() { listen(ctx, st, eng, hub, log) })
	log.Info("tidegated is up", "agents", *agentAddr, "admin", *adminAddr, "time_scale", cfg.TimeScale)

	select {
	case <-ctx.Done():
	case err = <-failed:
	}
	shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, s := range servers {
		if s.Shutdown(shut) != nil {
			_ = s.Close()
		}
	}
	if ctx.Err() != nil {
		wg.Wait()
		return nil
	}
	return err
}

// listen reacts to changes made by other replicas. After a reconnect it
// refreshes everything, because notices may have been missed.
func listen(ctx context.Context, st *store.Store, eng *engine.Engine, hub *stream.Hub, log *slog.Logger) {
	for attempt := 0; ctx.Err() == nil; attempt++ {
		began := time.Now()
		hub.Refresh(ctx, 0)
		err := st.Listen(ctx, func(n store.Notice) {
			if n.KeyID != 0 {
				hub.Refresh(ctx, n.KeyID)
			}
			eng.Wake()
		})
		if ctx.Err() != nil {
			return
		}
		log.Warn("lost the notification connection", "err", err)
		if time.Since(began) > time.Minute {
			attempt = 0
		}
		select {
		case <-ctx.Done():
		case <-time.After(200*time.Millisecond + backoff.FullJitter(200*time.Millisecond, 5*time.Second, attempt)):
		}
	}
}

func retry(ctx context.Context, limit time.Duration, f func() error) error {
	deadline := time.Now().Add(limit)
	for {
		err := f()
		if err == nil || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// putTokens reads name:role:token,... so a new installation has its first
// users. Only hashes are stored.
func putTokens(ctx context.Context, st *store.Store, list string) error {
	for _, item := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == '\n' }) {
		p := strings.SplitN(strings.TrimSpace(item), ":", 3)
		if len(p) != 3 || len(p[2]) < 16 {
			return errors.New("TIDEGATE_TOKENS: want name:role:token with tokens of at least 16 characters")
		}
		if err := st.PutToken(ctx, p[0], store.Role(p[1]), api.HashToken(p[2])); err != nil {
			return fmt.Errorf("store token %s: %w", p[0], err)
		}
	}
	return nil
}
