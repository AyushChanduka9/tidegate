package agent

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"

	pb "tidegate/gen/tidegate/v1"
	"tidegate/gen/tidegate/v1/tidegatev1connect"
)

type silentServer struct {
	tidegatev1connect.UnimplementedAgentServiceHandler
	connected chan struct{}
}

func (s silentServer) Connect(ctx context.Context, st *connect.BidiStream[pb.AgentMessage, pb.ServerMessage]) error {
	if _, err := st.Receive(); err != nil {
		return err
	}
	if err := st.Send(&pb.ServerMessage{}); err != nil {
		return err
	}
	s.connected <- struct{}{}
	<-ctx.Done()
	return nil
}

// An agent with an open, idle stream must still stop when it is told to.
func TestStopsWhileStreamIsIdle(t *testing.T) {
	h := silentServer{connected: make(chan struct{}, 8)}
	_, handler := tidegatev1connect.NewAgentServiceHandler(h)
	srv := httptest.NewUnstartedServer(handler)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	roots := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	a := New(Config{InstanceID: "i-1", Servers: []string{srv.URL}, TLS: &tls.Config{RootCAs: roots}, Heartbeat: time.Hour,
		Options: Options{Root: t.TempDir(), Env: "prod"}}, &HTTPApp{}, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	select {
	case <-h.connected:
	case <-time.After(10 * time.Second):
		t.Fatal("never connected")
	}
	time.Sleep(50 * time.Millisecond) // both sides are waiting now
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the agent did not stop")
	}
}
