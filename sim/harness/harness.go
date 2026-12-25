// Package harness starts a complete Tidegate installation for one experiment:
// a fresh database, real tidegated processes, and real agents with their own
// certificates, directories and applications.
package harness

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"

	pb "tidegate/gen/tidegate/v1"
	"tidegate/gen/tidegate/v1/tidegatev1connect"
	"tidegate/internal/agent"
	"tidegate/internal/pki"
	"tidegate/internal/signing"
	"tidegate/internal/store"
)

type Env struct {
	DSN        string // a Postgres user that may create databases
	Prometheus string
	Tidegated  string // path of the binary
	Work       string // scratch directory
	LogTo      io.Writer
}

type Cluster struct {
	RunID    string
	Dir      string
	Admin    tidegatev1connect.AdminServiceClient // approver "alice"
	CI       tidegatev1connect.AdminServiceClient // publisher "ci"
	Store    *store.Store                         // read-only use: checking results
	Replicas []*Replica

	env    Env
	ca     *pki.CA
	caPEM  []byte
	verify ed25519.PublicKey
	db     string
	agents sync.WaitGroup
	ctx    context.Context
	cancel context.CancelFunc
}

type Replica struct {
	Name     string
	AgentURL string
	AdminURL string
	args     []string
	env      []string
	log      io.Writer
	cmd      *exec.Cmd
	exited   chan struct{}
}

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

type auth string

func (a auth) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(a))
	return http.DefaultTransport.RoundTrip(r)
}

func freePort() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer l.Close()
	_, port, err := net.SplitHostPort(l.Addr().String())
	return port, err
}

// Start boots a cluster with the given number of replicas and extra flags.
func Start(ctx context.Context, env Env, replicas int, flags ...string) (*Cluster, error) {
	run := random(3)
	c := &Cluster{RunID: run, env: env, db: "tidegate_sim_" + run, Dir: filepath.Join(env.Work, run)}
	c.ctx, c.cancel = context.WithCancel(ctx)
	if err := c.sql(ctx, "CREATE DATABASE "+c.db); err != nil {
		return nil, fmt.Errorf("create database: %w", err)
	}
	dsn, err := url.Parse(env.DSN)
	if err != nil {
		return nil, err
	}
	dsn.Path = "/" + c.db

	if c.ca, err = pki.NewCA(); err != nil {
		return nil, err
	}
	caPair, err1 := c.ca.PEM()
	server, err2 := c.ca.IssueServer("127.0.0.1")
	priv, pub, err3 := signing.GenerateKey()
	if err := errors.Join(err1, err2, err3); err != nil {
		return nil, err
	}
	c.caPEM = caPair.CertPEM
	if c.verify, err = signing.ParsePublic(pub); err != nil {
		return nil, err
	}
	pkiDir := filepath.Join(c.Dir, "pki")
	if err := os.MkdirAll(pkiDir, 0o700); err != nil {
		return nil, err
	}
	for name, data := range map[string][]byte{"ca.pem": c.caPEM, "server.pem": server.CertPEM, "server-key.pem": server.KeyPEM, "signing-key.pem": priv} {
		if err := os.WriteFile(filepath.Join(pkiDir, name), data, 0o600); err != nil {
			return nil, err
		}
	}

	alice, ci := random(16), random(16)
	for i := range replicas {
		agentPort, err1 := freePort()
		adminPort, err2 := freePort()
		if err := errors.Join(err1, err2); err != nil {
			return nil, err
		}
		r := &Replica{Name: fmt.Sprintf("%s-%c", run, 'a'+i), AgentURL: "https://127.0.0.1:" + agentPort, AdminURL: "http://127.0.0.1:" + adminPort, log: env.LogTo,
			env: append(os.Environ(), "TIDEGATE_DSN="+dsn.String(), "TIDEGATE_TOKENS=alice:approver:"+alice+",ci:publisher:"+ci)}
		r.args = append([]string{"--name", r.Name, "--blobs", filepath.Join(c.Dir, "blobs"), "--pki", pkiDir, "--prometheus", env.Prometheus,
			"--agent-addr", "127.0.0.1:" + agentPort, "--admin-addr", "127.0.0.1:" + adminPort}, flags...)
		if err := r.Start(env.Tidegated); err != nil {
			return nil, err
		}
		c.Replicas = append(c.Replicas, r)
	}
	for _, r := range c.Replicas {
		if err := r.WaitReady(ctx); err != nil {
			return nil, err
		}
	}
	c.Admin = tidegatev1connect.NewAdminServiceClient(&http.Client{Transport: auth(alice)}, c.Replicas[0].AdminURL)
	c.CI = tidegatev1connect.NewAdminServiceClient(&http.Client{Transport: auth(ci)}, c.Replicas[0].AdminURL)
	c.Store, err = store.Open(ctx, dsn.String())
	return c, err
}

func (r *Replica) Start(binary string) error {
	r.cmd = exec.Command(binary, r.args...)
	r.cmd.Env, r.cmd.Stderr = r.env, r.log
	r.exited = make(chan struct{})
	if err := r.cmd.Start(); err != nil {
		return err
	}
	go func(cmd *exec.Cmd, exited chan struct{}) { _ = cmd.Wait(); close(exited) }(r.cmd, r.exited)
	return nil
}

func (r *Replica) WaitReady(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		resp, err := http.Get(r.AdminURL + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("replica %s did not become ready: %w", r.Name, err)
		case <-r.exited:
			return fmt.Errorf("replica %s exited while starting", r.Name)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Kill is SIGKILL: no lease release, no goodbye to the agents.
func (r *Replica) Kill() {
	_ = r.cmd.Process.Kill()
	<-r.exited
}

func (r *Replica) stop() {
	_ = r.cmd.Process.Signal(os.Interrupt)
	select {
	case <-r.exited:
	case <-time.After(8 * time.Second):
		r.Kill()
	}
}

// Binary is the control plane executable, for restarting a killed replica.
func (c *Cluster) Binary() string { return c.env.Tidegated }

func (c *Cluster) AgentURLs() []string {
	var out []string
	for _, r := range c.Replicas {
		out = append(out, r.AgentURL)
	}
	return out
}

// AgentConfig issues a certificate and returns a ready configuration.
func (c *Cluster) AgentConfig(instance string, labels map[string]string) (agent.Config, error) {
	p, err := c.ca.IssueAgent("prod", instance)
	if err != nil {
		return agent.Config{}, err
	}
	tls, err := pki.ClientTLS(c.caPEM, p)
	if err != nil {
		return agent.Config{}, err
	}
	return agent.Config{InstanceID: instance, Labels: labels, Servers: c.AgentURLs(), TLS: tls, Heartbeat: 2 * time.Second,
		Options: agent.Options{Root: c.AgentRoot(instance), Env: "prod", VerifyKey: c.verify, ProbeInterval: 500 * time.Millisecond}}, nil
}

func (c *Cluster) AgentRoot(instance string) string { return filepath.Join(c.Dir, "agents", instance) }

// RunAgent runs an agent until the cluster stops.
func (c *Cluster) RunAgent(cfg agent.Config, app agent.App) {
	c.agents.Go(func() {
		if err := agent.New(cfg, app, slog.New(slog.DiscardHandler)).Run(c.ctx); err != nil {
			fmt.Fprintln(os.Stderr, "agent", cfg.InstanceID, err)
		}
	})
}

// WaitOnline blocks until n instances are registered.
func (c *Cluster) WaitOnline(ctx context.Context, n int) error {
	return Until(ctx, time.Minute, "agents to connect", func() (bool, error) {
		resp, err := c.Admin.ListInstances(ctx, connect.NewRequest(&pb.ListInstancesRequest{Env: "prod"}))
		return err == nil && len(resp.Msg.Instances) >= n, err
	})
}

// PutKey applies a key and gives it its first version.
func (c *Cluster) PutKey(ctx context.Context, yaml, key string, first []byte) error {
	if _, err := c.Admin.PutKey(ctx, connect.NewRequest(&pb.PutKeyRequest{DefinitionYaml: yaml})); err != nil {
		return err
	}
	pub, err := c.Publish(ctx, key, first)
	if err != nil {
		return err
	}
	_, err = c.Admin.SetFirstVersion(ctx, connect.NewRequest(&pb.SetFirstVersionRequest{Env: "prod", Key: key, Digest: pub.Digest}))
	return err
}

func (c *Cluster) Publish(ctx context.Context, key string, content []byte) (*pb.PublishResponse, error) {
	resp, err := c.CI.Publish(ctx, connect.NewRequest(&pb.PublishRequest{Env: "prod", Key: key, Content: content}))
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

func (c *Cluster) Key(ctx context.Context, key string) (*pb.KeySummary, error) {
	resp, err := c.Admin.GetKey(ctx, connect.NewRequest(&pb.GetKeyRequest{Env: "prod", Key: key}))
	if err != nil {
		return nil, err
	}
	return resp.Msg.Summary, nil
}

// WaitRollout blocks until a rollout is finished, or paused, and returns it.
func (c *Cluster) WaitRollout(ctx context.Context, id int64, limit time.Duration) (*store.Rollout, error) {
	var r *store.Rollout
	err := Until(ctx, limit, fmt.Sprintf("rollout %d", id), func() (done bool, err error) {
		r, err = c.Store.LoadRollout(ctx, id)
		return err == nil && (r.State.Terminal() || r.State == "PAUSED"), err
	})
	return r, err
}

// Until polls f. The last error is part of the timeout message.
func Until(ctx context.Context, limit time.Duration, what string, f func() (bool, error)) error {
	deadline := time.Now().Add(limit)
	for {
		ok, err := f()
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.Join(fmt.Errorf("gave up waiting for %s after %s", what, limit), err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (c *Cluster) sql(ctx context.Context, q string) error {
	conn, err := pgx.Connect(ctx, c.env.DSN)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, q)
	return err
}

func (c *Cluster) Stop() {
	c.cancel()
	c.agents.Wait()
	for _, r := range c.Replicas {
		r.stop()
	}
	if c.Store != nil {
		c.Store.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.sql(ctx, "DROP DATABASE IF EXISTS "+c.db+" WITH (FORCE)"); err != nil {
		fmt.Fprintln(os.Stderr, "drop database:", err)
	}
	_ = os.RemoveAll(c.Dir)
}
