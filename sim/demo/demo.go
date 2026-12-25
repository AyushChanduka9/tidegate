// Package demo keeps a small fleet alive beside a real control plane, so the
// dashboard has something to show and tg has something to roll out to.
package demo

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"

	pb "tidegate/gen/tidegate/v1"
	"tidegate/gen/tidegate/v1/tidegatev1connect"
	"tidegate/internal/agent"
	"tidegate/internal/pki"
	"tidegate/internal/signing"
	"tidegate/sim/replays"
	"tidegate/sim/services"
)

type Options struct {
	Admin   tidegatev1connect.AdminServiceClient
	Servers []string // agent URLs of the control plane
	PKI     string   // directory written by "tg pki init"
	Root    string   // where agents keep their state
	RPS     int
	Metrics *replays.Swap
	Log     *slog.Logger
}

// group is a set of servers that all run one service and read one key.
type group struct {
	replay string
	role   string
	size   int
}

var groups = []group{{"bot-features", "bots", 40}, {"killswitch", "waf", 40}}

func Run(ctx context.Context, o Options) error {
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(o.PKI, name))
		if err != nil {
			o.Log.Error("read key material", "err", err)
		}
		return b
	}
	caPEM := read("ca.pem")
	ca, err := pki.LoadCA(pki.Pair{CertPEM: caPEM, KeyPEM: read("ca-key.pem")})
	if err != nil {
		return fmt.Errorf("development CA in %s: %w", o.PKI, err)
	}
	verify, err := signing.ParsePublic(read("verify-key.pem"))
	if err != nil {
		return err
	}

	fleet := &services.Fleet{}
	var agents sync.WaitGroup
	defer agents.Wait()
	for _, g := range groups {
		rp, err := find(g.replay)
		if err != nil {
			return err
		}
		if err := firstVersion(ctx, o, rp, g.role); err != nil {
			return fmt.Errorf("prepare %s: %w", rp.Key, err)
		}
		old := int(rp.OldShare*float64(g.size) + 0.5)
		for i := range g.size {
			version := "v2"
			if i < old {
				version = "v1"
			}
			id := fmt.Sprintf("%s-%02d", g.role, i+1)
			labels := map[string]string{"role": g.role, "proxy_version": version}
			root := filepath.Join(o.Root, id)
			p, err := services.NewProcess(id, labels, root, "prod", rp.Key, func() services.App { return rp.NewApp(version) }, rp.IsBad)
			if err != nil {
				return err
			}
			fleet.Add(p)
			p.Start()
			defer p.Stop()
			cert, err := ca.IssueAgent("prod", id)
			if err != nil {
				return err
			}
			tls, err := pki.ClientTLS(caPEM, cert)
			if err != nil {
				return err
			}
			cfg := agent.Config{InstanceID: id, Labels: labels, Servers: o.Servers, TLS: tls,
				Options: agent.Options{Root: root, Env: "prod", VerifyKey: verify, ProbeInterval: 500 * time.Millisecond}}
			app := &agent.HTTPApp{HealthURL: p.URL("/healthz"), ReloadURL: p.URL("/tidegate/reload"), Client: &http.Client{}}
			agents.Go(func() {
				if err := agent.New(cfg, app, slog.New(slog.DiscardHandler)).Run(ctx); err != nil {
					o.Log.Error("agent", "instance", id, "err", err)
				}
			})
		}
	}
	o.Metrics.Set(fleet)
	o.Log.Info("the demo fleet is up", "servers", len(fleet.Processes))
	(&services.Load{}).Run(ctx, fleet, o.RPS)
	return nil
}

func find(name string) (replays.Replay, error) {
	for _, r := range replays.All {
		if r.Name == name {
			return r, nil
		}
	}
	return replays.Replay{}, fmt.Errorf("no replay %q", name)
}

// firstVersion creates the key and gives it a good config, once.
func firstVersion(ctx context.Context, o Options, rp replays.Replay, role string) error {
	yaml := strings.Replace(rp.KeyYAML, "{role: edge}", "{role: "+role+"}", 1)
	var err error
	for range 30 { // the control plane may still be starting
		if _, err = o.Admin.PutKey(ctx, connect.NewRequest(&pb.PutKeyRequest{DefinitionYaml: yaml})); err == nil || connect.CodeOf(err) != connect.CodeUnavailable {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	if err != nil {
		return err
	}
	k, err := o.Admin.GetKey(ctx, connect.NewRequest(&pb.GetKeyRequest{Env: "prod", Key: rp.Key}))
	if err != nil || k.Msg.Summary.StableDigest != "" {
		return err
	}
	pub, err := o.Admin.Publish(ctx, connect.NewRequest(&pb.PublishRequest{Env: "prod", Key: rp.Key, Content: rp.Good(0)}))
	if err != nil {
		return err
	}
	_, err = o.Admin.SetFirstVersion(ctx, connect.NewRequest(&pb.SetFirstVersionRequest{Env: "prod", Key: rp.Key, Digest: pub.Msg.Digest}))
	return err
}
