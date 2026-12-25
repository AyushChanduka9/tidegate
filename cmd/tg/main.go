// Command tg is the command-line client.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"connectrpc.com/connect"
	"github.com/goccy/go-yaml"

	pb "tidegate/gen/tidegate/v1"
	"tidegate/gen/tidegate/v1/tidegatev1connect"
	"tidegate/internal/keydef"
	"tidegate/internal/pki"
	"tidegate/internal/signing"
)

const usage = `tg - safe rollout for configuration

  tg key apply -f key.yaml                 create or change a key
  tg keys                                  list keys
  tg publish KEY FILE [--emergency REASON] publish a version
  tg first-version KEY DIGEST              give a new key its first version
  tg status KEY [--watch]                  current rollout and why it is where it is
  tg diff KEY                              what the newest rollout changes
  tg approve|pause|resume|abort ID [--reason TEXT]
  tg unfreeze KEY --reason TEXT            let a frozen key roll out again
  tg release KEY DIGEST --reason TEXT      lift a version's quarantine
  tg history KEY                           past rollouts
  tg pki init DIR [--hosts a,b]            development CA, server and signing keys
  tg pki agent DIR INSTANCE [--env ENV]    certificate for one agent, in DIR/agents/INSTANCE

Set TIDEGATE_URL (default http://localhost:8080) and TIDEGATE_TOKEN.
Commands that take a KEY also take --env (default prod).
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		var ce *connect.Error
		if errors.As(err, &ce) {
			err = errors.New(ce.Message())
		}
		fmt.Fprintln(os.Stderr, "tg:", err)
		os.Exit(1)
	}
}

type token string

func (t token) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(t))
	return http.DefaultTransport.RoundTrip(r)
}

type options struct {
	env, file, reason, emergency, hosts string
	watch                               bool
}

// parse lets flags stand before or after the arguments.
func parse(args []string) (options, []string, error) {
	var o options
	fs := flag.NewFlagSet("tg", flag.ContinueOnError)
	fs.StringVar(&o.env, "env", "prod", "environment")
	fs.StringVar(&o.file, "f", "", "file")
	fs.StringVar(&o.reason, "reason", "", "reason, stored in the audit log")
	fs.StringVar(&o.emergency, "emergency", "", "reason for an emergency rollout")
	fs.StringVar(&o.hosts, "hosts", "localhost,127.0.0.1", "names in the server certificate")
	fs.BoolVar(&o.watch, "watch", false, "keep printing changes")
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return o, nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return o, pos, nil
		}
		pos, args = append(pos, args[0]), args[1:]
	}
}

func run(ctx context.Context, args []string) error {
	o, pos, err := parse(args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		fmt.Print(usage)
		return nil
	}
	cmd, pos := pos[0], pos[1:]
	need := func(n int) error {
		if len(pos) != n {
			return fmt.Errorf("%s: wrong number of arguments\n\n%s", cmd, usage)
		}
		return nil
	}
	url := os.Getenv("TIDEGATE_URL")
	if url == "" {
		url = "http://localhost:8080"
	}
	api := tidegatev1connect.NewAdminServiceClient(&http.Client{Transport: token(os.Getenv("TIDEGATE_TOKEN"))}, url)

	switch cmd {
	case "pki":
		return pkiCommand(o, pos)
	case "key":
		if len(pos) != 1 || pos[0] != "apply" || o.file == "" {
			return errors.New("want: tg key apply -f key.yaml")
		}
		def, err := inlineSchema(o.file)
		if err != nil {
			return err
		}
		resp, err := api.PutKey(ctx, connect.NewRequest(&pb.PutKeyRequest{DefinitionYaml: def}))
		if err != nil {
			return err
		}
		fmt.Printf("applied %s in %s\n", resp.Msg.Key, resp.Msg.Env)
		return nil
	case "keys":
		return listKeys(ctx, api)
	case "publish":
		if err := need(2); err != nil {
			return err
		}
		content, err := os.ReadFile(pos[1])
		if err != nil {
			return err
		}
		resp, err := api.Publish(ctx, connect.NewRequest(&pb.PublishRequest{Env: o.env, Key: pos[0], Content: content, EmergencyReason: o.emergency}))
		if err != nil {
			return err
		}
		fmt.Printf("%s\n%s\n", resp.Msg.Digest, resp.Msg.Message)
		if resp.Msg.RolloutId != 0 {
			fmt.Printf("rollout %d\n", resp.Msg.RolloutId)
		}
		return nil
	case "first-version":
		if err := need(2); err != nil {
			return err
		}
		_, err := api.SetFirstVersion(ctx, connect.NewRequest(&pb.SetFirstVersionRequest{Env: o.env, Key: pos[0], Digest: pos[1]}))
		return done(err, "first version set")
	case "status":
		if err := need(1); err != nil {
			return err
		}
		return status(ctx, api, o, pos[0])
	case "diff":
		if err := need(1); err != nil {
			return err
		}
		r, err := newest(ctx, api, o.env, pos[0])
		if err != nil {
			return err
		}
		fmt.Printf("rollout %d: %.12s -> %.12s\n%s", r.Rollout.Id, r.Rollout.FromDigest, r.Rollout.ToDigest, r.Diff)
		return nil
	case "history":
		if err := need(1); err != nil {
			return err
		}
		return history(ctx, api, o.env, pos[0])
	case "approve", "pause", "resume", "abort":
		if err := need(1); err != nil {
			return err
		}
		id, err := strconv.ParseInt(pos[0], 10, 64)
		if err != nil {
			return fmt.Errorf("%q is not a rollout ID", pos[0])
		}
		call := map[string]func(context.Context, *connect.Request[pb.RolloutActionRequest]) (*connect.Response[pb.RolloutActionResponse], error){
			"approve": api.Approve, "pause": api.Pause, "resume": api.Resume, "abort": api.Abort}[cmd]
		resp, err := call(ctx, connect.NewRequest(&pb.RolloutActionRequest{Id: id, Reason: o.reason}))
		if err != nil {
			return err
		}
		fmt.Printf("rollout %d is %s\n", id, resp.Msg.State)
		return nil
	case "unfreeze":
		if err := need(1); err != nil {
			return err
		}
		_, err := api.Unfreeze(ctx, connect.NewRequest(&pb.UnfreezeRequest{Env: o.env, Key: pos[0], Reason: o.reason}))
		return done(err, "unfrozen")
	case "release":
		if err := need(2); err != nil {
			return err
		}
		_, err := api.ReleaseQuarantine(ctx, connect.NewRequest(&pb.ReleaseQuarantineRequest{Env: o.env, Key: pos[0], Digest: pos[1], Reason: o.reason}))
		return done(err, "quarantine lifted")
	}
	return fmt.Errorf("unknown command %q\n\n%s", cmd, usage)
}

func done(err error, msg string) error {
	if err == nil {
		fmt.Println(msg)
	}
	return err
}

// inlineSchema replaces guards.schema, a path next to the YAML file, with the
// schema itself.
func inlineSchema(file string) (string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	var d keydef.Definition
	if err := yaml.UnmarshalWithOptions(b, &d, yaml.Strict()); err != nil {
		return "", err
	}
	if d.Guards.Schema != "" {
		s, err := os.ReadFile(filepath.Join(filepath.Dir(file), d.Guards.Schema))
		if err != nil {
			return "", err
		}
		d.Guards.SchemaInline = string(s)
	}
	out, err := yaml.Marshal(d)
	return string(out), err
}

func listKeys(ctx context.Context, api tidegatev1connect.AdminServiceClient) error {
	resp, err := api.ListKeys(ctx, connect.NewRequest(&pb.ListKeysRequest{}))
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ENV\tKEY\tSOURCE\tSTABLE\tROLLOUT\tFROZEN")
	for _, k := range resp.Msg.Keys {
		active := "-"
		if k.ActiveRolloutId != 0 {
			active = strconv.FormatInt(k.ActiveRolloutId, 10)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%.12s\t%s\t%s\n", k.Env, k.Key, k.Source, k.StableDigest, active, k.FrozenReason)
	}
	return w.Flush()
}

func newest(ctx context.Context, api tidegatev1connect.AdminServiceClient, env, key string) (*pb.GetRolloutResponse, error) {
	list, err := api.ListRollouts(ctx, connect.NewRequest(&pb.ListRolloutsRequest{Env: env, Key: key, Limit: 1}))
	if err != nil {
		return nil, err
	}
	if len(list.Msg.Rollouts) == 0 {
		return nil, fmt.Errorf("%s has no rollouts in %s", key, env)
	}
	r, err := api.GetRollout(ctx, connect.NewRequest(&pb.GetRolloutRequest{Id: list.Msg.Rollouts[0].Id}))
	if err != nil {
		return nil, err
	}
	return r.Msg, nil
}

func status(ctx context.Context, api tidegatev1connect.AdminServiceClient, o options, key string) error {
	last := ""
	for {
		r, err := newest(ctx, api, o.env, key)
		if err != nil {
			return err
		}
		if text := describe(r); text != last {
			fmt.Print(text)
			last = text
		}
		if !o.watch {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

func describe(r *pb.GetRolloutResponse) string {
	var b strings.Builder
	ro := r.Rollout
	fmt.Fprintf(&b, "rollout %d  %s", ro.Id, ro.State)
	if ro.Waves > 0 {
		fmt.Fprintf(&b, "  wave %d/%d %s", ro.CurrentWave, ro.Waves, ro.WavePhase)
	}
	fmt.Fprintf(&b, "  profile %s\n", ro.Profile)
	if ro.Reason != "" {
		fmt.Fprintf(&b, "  reason: %s\n", ro.Reason)
	}
	counts := map[string]int{}
	for _, t := range r.Targets {
		counts[t.Status]++
	}
	for _, s := range []string{"WAITING", "ASSIGNED", "APPLIED", "REVERTED", "LOST", "ROLLED_BACK"} {
		if counts[s] > 0 {
			fmt.Fprintf(&b, "  %s %d", strings.ToLower(s), counts[s])
		}
	}
	if len(counts) > 0 {
		b.WriteString("\n")
	}
	return b.String()
}

func history(ctx context.Context, api tidegatev1connect.AdminServiceClient, env, key string) error {
	list, err := api.ListRollouts(ctx, connect.NewRequest(&pb.ListRolloutsRequest{Env: env, Key: key, Limit: 50}))
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tCREATED\tVERSION\tBY\tPROFILE\tSTATE\tREASON")
	for _, r := range list.Msg.Rollouts {
		fmt.Fprintf(w, "%d\t%s\t%.12s\t%s\t%s\t%s\t%s\n", r.Id, r.CreatedAt.AsTime().Local().Format("Jan 02 15:04:05"), r.ToDigest, r.PublishedBy, r.Profile, r.State, strings.ReplaceAll(r.Reason, "\n", "; "))
	}
	return w.Flush()
}

// --- development certificates ---

func write(dir string, files map[string][]byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func pkiCommand(o options, pos []string) error {
	switch {
	case len(pos) == 2 && pos[0] == "init":
		dir := pos[1]
		if _, err := os.Stat(filepath.Join(dir, "ca.pem")); err == nil {
			fmt.Println("keeping the existing CA in", dir)
			return nil
		}
		ca, err := pki.NewCA()
		if err != nil {
			return err
		}
		caPair, err := ca.PEM()
		if err != nil {
			return err
		}
		server, err := ca.IssueServer(strings.Split(o.hosts, ",")...)
		if err != nil {
			return err
		}
		priv, pub, err := signing.GenerateKey()
		if err != nil {
			return err
		}
		return done(write(dir, map[string][]byte{"ca.pem": caPair.CertPEM, "ca-key.pem": caPair.KeyPEM, "server.pem": server.CertPEM,
			"server-key.pem": server.KeyPEM, "signing-key.pem": priv, "verify-key.pem": pub}), "development keys written to "+dir)
	case len(pos) == 3 && pos[0] == "agent":
		dir, instance := pos[1], pos[2]
		caCert, err1 := os.ReadFile(filepath.Join(dir, "ca.pem"))
		caKey, err2 := os.ReadFile(filepath.Join(dir, "ca-key.pem"))
		verify, err3 := os.ReadFile(filepath.Join(dir, "verify-key.pem"))
		if err := errors.Join(err1, err2, err3); err != nil {
			return err
		}
		ca, err := pki.LoadCA(pki.Pair{CertPEM: caCert, KeyPEM: caKey})
		if err != nil {
			return err
		}
		p, err := ca.IssueAgent(o.env, instance)
		if err != nil {
			return err
		}
		out := filepath.Join(dir, "agents", instance)
		return done(write(out, map[string][]byte{"ca.pem": caCert, "agent.pem": p.CertPEM, "agent-key.pem": p.KeyPEM, "verify-key.pem": verify}), "written to "+out)
	}
	return errors.New("want: tg pki init DIR, or tg pki agent DIR INSTANCE")
}
