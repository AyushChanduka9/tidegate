package agent

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"connectrpc.com/connect"

	pb "tidegate/gen/tidegate/v1"
	"tidegate/gen/tidegate/v1/tidegatev1connect"
	"tidegate/internal/backoff"
	"tidegate/internal/keydef"
)

type Config struct {
	Options
	InstanceID string
	Labels     map[string]string
	Servers    []string // https URLs of control plane replicas
	TLS        *tls.Config
	Heartbeat  time.Duration
	// Backoff returns the wait before reconnect number attempt. The default is
	// full jitter between 0 and min(30s, 500ms*2^attempt).
	Backoff func(attempt int) time.Duration
}

type Agent struct {
	cfg   Config
	app   App
	log   *slog.Logger
	http  *http.Client
	first chan struct{} // closed at the first successful connection
	once  sync.Once

	mu      sync.Mutex
	keepers map[string]*keeper
	stream  *connect.BidiStreamForClient[pb.AgentMessage, pb.ServerMessage]
	server  string
	wg      sync.WaitGroup
	root    context.Context // ends with Run; keepers outlive single connections
}

func New(cfg Config, app App, log *slog.Logger) *Agent {
	cfg.defaults()
	if cfg.Heartbeat == 0 {
		cfg.Heartbeat = 5 * time.Second
	}
	if cfg.Backoff == nil {
		cfg.Backoff = func(n int) time.Duration { return backoff.FullJitter(500*time.Millisecond, 30*time.Second, n) }
	}
	return &Agent{cfg: cfg, app: app, log: log.With("instance", cfg.InstanceID), first: make(chan struct{}), keepers: map[string]*keeper{},
		http: &http.Client{Transport: &http.Transport{TLSClientConfig: cfg.TLS, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 10 * time.Second,
			// Notices a dead control plane without waiting for TCP to give up.
			HTTP2: &http.HTTP2Config{SendPingTimeout: 10 * time.Second, PingTimeout: 5 * time.Second}}}}
}

// Run protects the application until ctx ends. The control plane is optional
// for that: everything needed to revert is on the local disk.
func (a *Agent) Run(ctx context.Context) error {
	a.root = ctx
	keys, err := knownKeys(a.cfg.Root, a.cfg.Env)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if _, err := a.keeper(k); err != nil {
			return err
		}
	}
	defer a.wg.Wait()
	defer a.http.CloseIdleConnections()
	for attempt := 0; ctx.Err() == nil; attempt++ {
		began := time.Now()
		err := a.session(ctx)
		if ctx.Err() != nil {
			break
		}
		if time.Since(began) > 30*time.Second {
			attempt = 0
		}
		wait := a.cfg.Backoff(attempt)
		a.log.Warn("control plane connection ended", "err", err, "retry_in", wait)
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
	return nil
}

func (a *Agent) keeper(key string) (*keeper, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if k := a.keepers[key]; k != nil {
		return k, nil
	}
	if !keydef.ValidKey(key) { // it becomes a path
		return nil, errors.New("invalid key name from the control plane")
	}
	k, err := newKeeper(key, a.cfg.Options, a.app, a.fetch, a.report, a.first, a.log)
	if err != nil {
		return nil, err
	}
	a.keepers[key] = k
	a.wg.Go(func() { k.run(a.root) })
	return k, nil
}

func (a *Agent) session(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	server := a.cfg.Servers[rand.IntN(len(a.cfg.Servers))]
	s := tidegatev1connect.NewAgentServiceClient(a.http, server).Connect(ctx)
	defer func() { _ = s.CloseResponse() }()
	// HTTP/2 does not look at ctx while it waits for the next message to send,
	// so an idle stream survives its context unless the sending side is closed.
	defer context.AfterFunc(ctx, func() { _ = s.CloseRequest() })()
	defer func() { _ = s.CloseRequest() }()
	if err := s.Send(&pb.AgentMessage{Msg: &pb.AgentMessage_Hello{Hello: &pb.Hello{
		InstanceId: a.cfg.InstanceID, Env: a.cfg.Env, Labels: a.cfg.Labels}}}); err != nil {
		_, rerr := s.Receive() // carries the server's reason
		return errors.Join(err, rerr)
	}
	a.mu.Lock()
	a.stream, a.server = s, server
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.stream = nil
		a.mu.Unlock()
	}()
	go func() {
		t := time.NewTicker(a.cfg.Heartbeat)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if a.send(&pb.AgentMessage{Msg: &pb.AgentMessage_Heartbeat{Heartbeat: &pb.Heartbeat{}}}) != nil {
					cancel()
					return
				}
			}
		}
	}()
	for {
		m, err := s.Receive()
		if err != nil {
			return err
		}
		a.once.Do(func() { close(a.first) })
		if err := a.dispatch(ctx, m); err != nil {
			a.log.Error("message ignored", "err", err)
		}
	}
}

func (a *Agent) dispatch(ctx context.Context, m *pb.ServerMessage) error {
	switch {
	case m.GetAssignment() != nil:
		x := m.GetAssignment()
		k, err := a.keeper(x.Key)
		if err != nil {
			return err
		}
		select {
		case k.assignments <- Assignment{x.Key, x.Digest, x.Generation, x.RolloutId, x.Signature, time.Duration(x.TrialMs) * time.Millisecond}:
		case <-ctx.Done():
		}
	case m.GetStable() != nil:
		x := m.GetStable()
		k, err := a.keeper(x.Key)
		if err != nil {
			return err
		}
		select {
		case k.stable <- x.Digest:
		case <-ctx.Done():
		}
	}
	return nil
}

func (a *Agent) send(m *pb.AgentMessage) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stream == nil {
		return errors.New("not connected")
	}
	return a.stream.Send(m)
}

// report is best effort: after a reconnect the control plane sends the
// assignment again and the keeper repeats its last outcome.
func (a *Agent) report(key string, o Outcome) {
	r := map[Result]pb.ApplyReport_Result{Applied: pb.ApplyReport_RESULT_APPLIED, Reverted: pb.ApplyReport_RESULT_REVERTED, Rejected: pb.ApplyReport_RESULT_REJECTED}[o.Result]
	if err := a.send(&pb.AgentMessage{Msg: &pb.AgentMessage_Report{Report: &pb.ApplyReport{
		Key: key, Digest: o.Digest, Generation: o.Generation, Result: r, Reason: o.Reason}}}); err != nil {
		a.log.Warn("report not sent, will repeat after reconnecting", "key", key, "err", err)
	}
}

func (a *Agent) fetch(ctx context.Context, key, digest string) ([]byte, error) {
	a.mu.Lock()
	server := a.server
	a.mu.Unlock()
	s, err := tidegatev1connect.NewAgentServiceClient(a.http, server).GetBlob(ctx, connect.NewRequest(&pb.GetBlobRequest{Key: key, Digest: digest}))
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var data []byte
	for s.Receive() {
		data = append(data, s.Msg().Data...)
		if len(data) > 64<<20 {
			return nil, errors.New("content is larger than 64 MiB")
		}
	}
	return data, s.Err()
}
