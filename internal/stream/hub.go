// Package stream serves agents: one long-lived stream each, plus downloads.
package stream

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"golang.org/x/time/rate"

	pb "tidegate/gen/tidegate/v1"
	"tidegate/gen/tidegate/v1/tidegatev1connect"
	"tidegate/internal/backoff"
	"tidegate/internal/blob"
	"tidegate/internal/pki"
	"tidegate/internal/store"
)

var (
	connected = promauto.NewGauge(prometheus.GaugeOpts{Name: "tidegate_agents_connected", Help: "Open agent streams on this replica."})
	admitted  = promauto.NewCounterVec(prometheus.CounterOpts{Name: "tidegate_agent_streams_total", Help: "Agent stream attempts."}, []string{"result"})
	sent      = promauto.NewCounter(prometheus.CounterOpts{Name: "tidegate_assignments_sent_total", Help: "Assignments sent to agents."})
)

const (
	resyncEvery = 30 * time.Second
	chunkSize   = 64 << 10
)

type Hub struct {
	store   *store.Store
	blobs   blob.Store
	limiter *rate.Limiter
	trial   time.Duration
	log     *slog.Logger

	mu      sync.Mutex
	conns   map[string]*conn
	touched map[string]bool
}

var _ tidegatev1connect.AgentServiceHandler = (*Hub)(nil)

// NewHub limits new streams to perSecond: after an outage the whole fleet
// reconnects, and Google's June 2025 recovery was slowed by such a stampede.
func NewHub(st *store.Store, blobs blob.Store, perSecond float64, trial time.Duration, log *slog.Logger) *Hub {
	return &Hub{store: st, blobs: blobs, limiter: rate.NewLimiter(rate.Limit(perSecond), int(max(perSecond/4, 1))),
		trial: trial, log: log, conns: map[string]*conn{}, touched: map[string]bool{}}
}

// conn is one agent. New states replace older ones that were not sent yet, so
// a slow agent never builds up a queue.
type conn struct {
	id     string
	cancel context.CancelFunc
	signal chan struct{}
	mu     sync.Mutex
	next   map[string]store.Desired
}

func (c *conn) offer(d store.Desired) {
	c.mu.Lock()
	if old, ok := c.next[d.Key]; !ok || d.Generation >= old.Generation {
		c.next[d.Key] = d
	}
	c.mu.Unlock()
	select {
	case c.signal <- struct{}{}:
	default:
	}
}

func (c *conn) take() map[string]store.Desired {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.next
	c.next = map[string]store.Desired{}
	return out
}

type identityKey struct{}
type identity struct{ env, instance string }

// Handler returns the mTLS-only HTTP handler.
func (h *Hub) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle(tidegatev1connect.NewAgentServiceHandler(h, connect.WithReadMaxBytes(1<<20)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := peer(r.TLS)
		if err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), identityKey{}, id)))
	})
}

func peer(state *tls.ConnectionState) (identity, error) {
	if state == nil || len(state.VerifiedChains) == 0 {
		return identity{}, errors.New("a client certificate is required")
	}
	env, instance, err := pki.Identity(state.PeerCertificates[0])
	return identity{env, instance}, err
}

func (h *Hub) Connect(ctx context.Context, s *connect.BidiStream[pb.AgentMessage, pb.ServerMessage]) error {
	if !h.limiter.Allow() {
		admitted.WithLabelValues("rejected").Inc()
		return connect.NewError(connect.CodeResourceExhausted, errors.New("too many new streams, try again later"))
	}
	me := ctx.Value(identityKey{}).(identity)
	first, err := s.Receive()
	if err != nil {
		return err
	}
	hello := first.GetHello()
	if hello == nil || hello.Env != me.env || hello.InstanceId != me.instance {
		admitted.WithLabelValues("wrong_identity").Inc()
		return connect.NewError(connect.CodePermissionDenied, errors.New("hello does not match the client certificate"))
	}
	if err := h.store.RegisterInstance(ctx, me.env, me.instance, hello.Labels); errors.Is(err, store.ErrConflict) {
		admitted.WithLabelValues("wrong_identity").Inc()
		return connect.NewError(connect.CodePermissionDenied, err)
	} else if err != nil {
		h.log.Error("register", "instance", me.instance, "err", err)
		return connect.NewError(connect.CodeUnavailable, errors.New("cannot register now"))
	}
	admitted.WithLabelValues("accepted").Inc()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c := &conn{id: me.instance, cancel: cancel, signal: make(chan struct{}, 1), next: map[string]store.Desired{}}
	h.add(c)
	defer h.remove(c)
	// Added first, read second: a change in between is seen by one or both.
	if err := h.refresh(ctx, []string{c.id}, 0); err != nil {
		return connect.NewError(connect.CodeUnavailable, errors.New("cannot read assignments now"))
	}

	sendErr := make(chan error, 1)
	go func() {
		sendErr <- h.send(ctx, c, s)
		cancel()
	}()
	recvErr := make(chan error, 1)
	go func() { recvErr <- h.receive(ctx, me, s) }()
	select {
	case err = <-recvErr:
	case <-ctx.Done(): // the sender failed, or a newer stream took over
	}
	// Returning closes the response, so the sender has to be done with it.
	cancel()
	return cmp.Or(<-sendErr, err)
}

func (h *Hub) add(c *conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if old := h.conns[c.id]; old != nil {
		old.cancel() // the agent came back before we noticed it was gone
	}
	h.conns[c.id] = c
	connected.Set(float64(len(h.conns)))
}

func (h *Hub) remove(c *conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conns[c.id] == c {
		delete(h.conns, c.id)
	}
	connected.Set(float64(len(h.conns)))
}

func (h *Hub) send(ctx context.Context, c *conn, s *connect.BidiStream[pb.AgentMessage, pb.ServerMessage]) error {
	generation, stable := map[string]int64{}, map[string]string{}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-c.signal:
		}
		for key, d := range c.take() {
			if d.Generation > generation[key] {
				err := s.Send(&pb.ServerMessage{Msg: &pb.ServerMessage_Assignment{Assignment: &pb.Assignment{
					Key: key, Digest: d.Digest, Generation: d.Generation, RolloutId: d.RolloutID, Signature: d.Signature,
					TrialMs: int32(h.trial.Milliseconds())}}})
				if err != nil {
					return err
				}
				generation[key] = d.Generation
				sent.Inc()
			}
			if d.StableDigest != "" && d.StableDigest != stable[key] {
				err := s.Send(&pb.ServerMessage{Msg: &pb.ServerMessage_Stable{Stable: &pb.StableConfirmed{Key: key, Digest: d.StableDigest}}})
				if err != nil {
					return err
				}
				stable[key] = d.StableDigest
			}
		}
	}
}

func (h *Hub) receive(ctx context.Context, me identity, s *connect.BidiStream[pb.AgentMessage, pb.ServerMessage]) error {
	for {
		m, err := s.Receive()
		if err != nil {
			return err
		}
		h.touch(me.instance)
		r := m.GetReport()
		if r == nil {
			continue
		}
		rep := store.Report{Env: me.env, InstanceID: me.instance, Key: r.Key, Digest: r.Digest, Generation: r.Generation,
			Reverted: r.Result != pb.ApplyReport_RESULT_APPLIED, Reason: r.Reason}
		if r.Result == pb.ApplyReport_RESULT_REJECTED {
			rep.Reason = "rejected: " + r.Reason
		}
		// The stream stays open while the database is down, and the report
		// waits here instead of getting lost.
		for attempt := 0; ; attempt++ {
			if err = h.store.RecordReport(ctx, rep); err == nil {
				break
			}
			h.log.Error("record report", "instance", me.instance, "err", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(100*time.Millisecond + backoff.FullJitter(100*time.Millisecond, 5*time.Second, attempt)):
			}
		}
	}
}

func (h *Hub) touch(id string) {
	h.mu.Lock()
	h.touched[id] = true
	h.mu.Unlock()
}

// Run flushes heartbeats and resyncs until ctx ends.
func (h *Hub) Run(ctx context.Context) {
	flush, resync := time.NewTicker(time.Second), time.NewTicker(resyncEvery)
	defer flush.Stop()
	defer resync.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-flush.C:
			h.mu.Lock()
			ids := make([]string, 0, len(h.touched))
			for id := range h.touched {
				ids = append(ids, id)
			}
			clear(h.touched)
			h.mu.Unlock()
			if len(ids) == 0 {
				continue
			}
			if err := h.store.Touch(ctx, ids); err != nil && ctx.Err() == nil {
				h.log.Error("flush heartbeats", "err", err)
			}
		case <-resync.C:
			h.Refresh(ctx, 0) // covers lost notifications
		}
	}
}

// Refresh re-reads assignments of all agents on this replica; keyID 0 means
// every key.
func (h *Hub) Refresh(ctx context.Context, keyID int64) {
	h.mu.Lock()
	ids := make([]string, 0, len(h.conns))
	for id := range h.conns {
		ids = append(ids, id)
	}
	h.mu.Unlock()
	if len(ids) == 0 {
		return
	}
	if err := h.refresh(ctx, ids, keyID); err != nil && ctx.Err() == nil {
		h.log.Error("refresh assignments", "err", err)
	}
}

func (h *Hub) refresh(ctx context.Context, ids []string, keyID int64) error {
	desired, err := h.store.DesiredFor(ctx, ids, keyID)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, d := range desired {
		if c := h.conns[d.InstanceID]; c != nil {
			c.offer(d)
		}
	}
	return nil
}

func (h *Hub) GetBlob(ctx context.Context, req *connect.Request[pb.GetBlobRequest], s *connect.ServerStream[pb.BlobChunk]) error {
	me := ctx.Value(identityKey{}).(identity)
	ok, err := h.store.MayRead(ctx, me.env, me.instance, req.Msg.Key, req.Msg.Digest)
	if err != nil {
		return connect.NewError(connect.CodeUnavailable, errors.New("cannot look up the version now"))
	}
	if !ok {
		return connect.NewError(connect.CodeNotFound, errors.New("no such version"))
	}
	data, err := h.blobs.Get(ctx, req.Msg.Digest)
	if err != nil {
		h.log.Error("read blob", "digest", req.Msg.Digest, "err", err)
		return connect.NewError(connect.CodeUnavailable, errors.New("cannot read the content now"))
	}
	for len(data) > 0 {
		n := min(len(data), chunkSize)
		if err := s.Send(&pb.BlobChunk{Data: data[:n]}); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}
