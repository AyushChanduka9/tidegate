package services

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	tidegate "tidegate/sdk/go"
)

// restartDelay is systemd's RestartSec for these services.
const restartDelay = time.Second

// Process supervises one App on a real local port. A panic closes the port and
// loses all counters, exactly like a crashed process.
type Process struct {
	ID     string
	Labels map[string]string
	key    string
	newApp func() App
	sdk    *tidegate.Client
	addr   string
	// IsBad tells the simulator which content is the bad one. The service does
	// not know.
	isBad func([]byte) bool
	// Exit, when set, replaces the simulated crash with a real one.
	Exit func()

	mu       sync.Mutex
	app      App
	server   *http.Server
	metrics  *counters
	stopped  bool
	badNow   bool
	firstBad time.Time
	lastBad  time.Time // when it last left a bad state
	crashes  int
}

func NewProcess(id string, labels map[string]string, root, env, key string, newApp func() App, isBad func([]byte) bool) (*Process, error) {
	// Reserve a port once, so that the address survives restarts.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	addr := l.Addr().String()
	l.Close()
	return &Process{ID: id, Labels: labels, key: key, newApp: newApp, sdk: tidegate.New(root, env), addr: addr, isBad: isBad}, nil
}

// Listen replaces the random local port. Call it before Start.
func (p *Process) Listen(addr string) { p.addr = addr }

func (p *Process) URL(path string) string { return "http://" + p.addr + path }

// Start boots the process once and keeps restarting it after crashes.
func (p *Process) Start() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.boot()
}

func (p *Process) boot() {
	if p.stopped {
		return
	}
	p.app, p.metrics = p.newApp(), newCounters()
	if !p.load() {
		return // crashed while starting, already scheduled again
	}
	l, err := net.Listen("tcp", p.addr)
	if err != nil {
		p.crash()
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("/tidegate/reload", p.reload)
	mux.HandleFunc("/", p.serve)
	p.server = &http.Server{Handler: mux}
	go func(s *http.Server) { _ = s.Serve(l) }(p.server)
}

// load reads the config like a real start or reload would. The caller holds mu.
// It returns false when the process died.
func (p *Process) load() (alive bool) {
	defer func() {
		if v := recover(); v != nil {
			p.crash()
			alive = false
		}
	}()
	data, err := p.sdk.Read(p.key)
	if errors.Is(err, tidegate.ErrNoConfig) {
		return true // a fresh server waits for its first config
	} else if err != nil {
		panic(err)
	}
	p.mark(p.isBad(data))
	if err := p.app.Load(data); err != nil {
		panic(err) // these services do not handle a file they cannot parse
	}
	return true
}

func (p *Process) mark(bad bool) {
	now := time.Now()
	if bad && p.firstBad.IsZero() {
		p.firstBad = now
	}
	if p.badNow && !bad {
		p.lastBad = now
	}
	p.badNow = bad
}

// crash kills the process and schedules a restart. The caller holds mu.
func (p *Process) crash() {
	p.crashes++
	if p.Exit != nil {
		p.Exit()
	}
	if p.server != nil {
		_ = p.server.Close()
	}
	p.app, p.server, p.metrics = nil, nil, nil
	time.AfterFunc(restartDelay, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.app == nil {
			p.boot()
		}
	})
}

func (p *Process) reload(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("key") != p.key {
		return // some other key this service does not read
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.app == nil || !p.load() {
		panic(http.ErrAbortHandler) // the connection breaks, as with a dead process
	}
}

func (p *Process) serve(w http.ResponseWriter, _ *http.Request) {
	p.mu.Lock()
	if p.app == nil {
		p.mu.Unlock()
		panic(http.ErrAbortHandler)
	}
	resp := p.app.Serve()
	m := p.metrics
	p.mu.Unlock()
	time.Sleep(resp.Latency)
	m.observe(resp)
	if resp.Background {
		w.Header().Set("X-Background", "1")
	}
	w.Header().Set("X-Bot-Score", resp.Score)
	w.WriteHeader(resp.Code)
}

func (p *Process) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped = true
	if p.server != nil {
		_ = p.server.Close()
	}
	p.app, p.server, p.metrics = nil, nil, nil
}

// Exposure is what one server went through.
type Exposure struct {
	Exposed   bool
	Recovered bool
	From, To  time.Time
	Crashes   int
}

func (p *Process) Exposure() Exposure {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Exposure{!p.firstBad.IsZero(), !p.badNow && p.app != nil, p.firstBad, p.lastBad, p.crashes}
}

// --- metrics ---

var buckets = []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.5, 1}

type counters struct {
	mu        sync.Mutex
	codes     map[int]uint64
	scores    map[string]uint64
	latency   []uint64
	latencyN  uint64
	latencyMS float64
}

// Known labels start at zero. Prometheus cannot see the first jump of a series
// that appears with a value already in it.
func newCounters() *counters {
	return &counters{codes: map[int]uint64{200: 0, 500: 0, 502: 0, 503: 0}, scores: map[string]uint64{"0": 0, "1-99": 0}, latency: make([]uint64, len(buckets))}
}

func (c *counters) observe(r Response) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.codes[r.Code]++
	if r.Score != "" {
		c.scores[r.Score]++
	}
	s := r.Latency.Seconds()
	for i, le := range buckets {
		if s <= le {
			c.latency[i]++
		}
	}
	c.latencyN++
	c.latencyMS += s
}

// Fleet is a group of processes with one shared /metrics page. Series of dead
// processes are missing from it, as they would be in real life.
type Fleet struct {
	mu        sync.Mutex
	Processes []*Process
}

func (f *Fleet) Add(p *Process) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Processes = append(f.Processes, p)
}

func (f *Fleet) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	procs := append([]*Process(nil), f.Processes...)
	f.mu.Unlock()
	type alive struct {
		id string
		c  *counters
	}
	var up []alive
	for _, p := range procs {
		p.mu.Lock()
		if p.metrics != nil {
			up = append(up, alive{p.ID, p.metrics})
		}
		p.mu.Unlock()
	}
	each := func(name, kind string, f func(id string, c *counters)) {
		fmt.Fprintf(w, "# TYPE %s %s\n", name, kind)
		for _, a := range up {
			a.c.mu.Lock()
			f(a.id, a.c)
			a.c.mu.Unlock()
		}
	}
	each("http_requests_total", "counter", func(id string, c *counters) {
		for code, n := range c.codes {
			fmt.Fprintf(w, "http_requests_total{tg_instance=%q,code=\"%d\"} %d\n", id, code, n)
		}
	})
	each("bot_score_total", "counter", func(id string, c *counters) {
		for score, n := range c.scores {
			fmt.Fprintf(w, "bot_score_total{tg_instance=%q,score=%q} %d\n", id, score, n)
		}
	})
	each("http_request_duration_seconds", "histogram", func(id string, c *counters) {
		for i, le := range buckets {
			fmt.Fprintf(w, "http_request_duration_seconds_bucket{tg_instance=%q,le=\"%g\"} %d\n", id, le, c.latency[i])
		}
		fmt.Fprintf(w, "http_request_duration_seconds_bucket{tg_instance=%q,le=\"+Inf\"} %d\n", id, c.latencyN)
		fmt.Fprintf(w, "http_request_duration_seconds_sum{tg_instance=%q} %g\n", id, c.latencyMS)
		fmt.Fprintf(w, "http_request_duration_seconds_count{tg_instance=%q} %d\n", id, c.latencyN)
	})
}

// Load sends steady traffic to every server. It does not route around broken
// ones: a CDN edge or a regional service has users of its own.
type Load struct {
	Sent, Failed, Silent atomic.Int64
}

func (l *Load) Run(ctx context.Context, f *Fleet, perSecond int) {
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 8, MaxIdleConns: 0}}
	defer client.CloseIdleConnections()
	var wg sync.WaitGroup
	for _, p := range f.Processes {
		wg.Go(func() {
			t := time.NewTicker(time.Second / time.Duration(perSecond))
			defer t.Stop()
			slots := make(chan struct{}, 16)
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
				select {
				case slots <- struct{}{}:
				default:
					continue
				}
				wg.Go(func() {
					defer func() { <-slots }()
					l.one(ctx, client, p.URL("/"))
				})
			}
		})
	}
	wg.Wait()
}

func (l *Load) one(ctx context.Context, client *http.Client, url string) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	resp, err := client.Do(req)
	if ctx.Err() != nil {
		return
	}
	l.Sent.Add(1)
	if err != nil {
		l.Failed.Add(1)
		return
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	switch {
	case resp.Header.Get("X-Background") != "":
	case resp.StatusCode >= 500:
		l.Failed.Add(1)
	case resp.Header.Get("X-Bot-Score") == "0":
		l.Silent.Add(1) // answered, but a human was called a bot
	}
}
