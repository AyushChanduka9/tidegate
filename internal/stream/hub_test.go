package stream_test

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"

	pb "tidegate/gen/tidegate/v1"
	"tidegate/gen/tidegate/v1/tidegatev1connect"
	"tidegate/internal/blob"
	"tidegate/internal/keydef"
	"tidegate/internal/pki"
	"tidegate/internal/store"
	"tidegate/internal/store/storetest"
	"tidegate/internal/stream"
)

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

type rig struct {
	t     *testing.T
	url   string
	ca    *pki.CA
	caPEM []byte
}

func (r *rig) client(ca *pki.CA, env, instance string) tidegatev1connect.AgentServiceClient {
	cert := must[pki.Pair](r.t)(ca.IssueAgent(env, instance))
	tls, err := pki.ClientTLS(r.caPEM, cert)
	if err != nil {
		r.t.Fatal(err)
	}
	return tidegatev1connect.NewAgentServiceClient(&http.Client{Transport: &http.Transport{TLSClientConfig: tls, ForceAttemptHTTP2: true}}, r.url)
}

// hello connects, introduces itself and returns the first answer.
func (r *rig) hello(c tidegatev1connect.AgentServiceClient, env, instance, role string) (*pb.ServerMessage, error) {
	s := c.Connect(r.t.Context())
	r.t.Cleanup(func() { _ = s.CloseRequest(); _ = s.CloseResponse() })
	_ = s.Send(&pb.AgentMessage{Msg: &pb.AgentMessage_Hello{Hello: &pb.Hello{InstanceId: instance, Env: env, Labels: map[string]string{"role": role}}}})
	return s.Receive()
}

func read(t *testing.T, c tidegatev1connect.AgentServiceClient, key, digest string) (string, error) {
	s, err := c.GetBlob(t.Context(), connect.NewRequest(&pb.GetBlobRequest{Key: key, Digest: digest}))
	if err != nil {
		return "", err
	}
	defer s.Close()
	var data []byte
	for s.Receive() {
		data = append(data, s.Msg().Data...)
	}
	return string(data), s.Err()
}

func wantCode(t *testing.T, what string, err error, want connect.Code) {
	t.Helper()
	if connect.CodeOf(err) != want || err == nil {
		t.Errorf("%s: got %v, want %s", what, err, want)
	}
}

// The certificate decides who an agent is and what it may read.
func TestAgentsAreWhoTheirCertificateSays(t *testing.T) {
	st, ctx := storetest.Open(t), t.Context()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	blobs := must[blob.Store](t)(blob.Open(ctx, t.TempDir()))
	const key, content = "edge/a", "secret of the edge"
	sum := sha256.Sum256([]byte(content))
	digest := hex.EncodeToString(sum[:])
	if err := blobs.Put(ctx, digest, []byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := st.PutKey(ctx, &keydef.Definition{Key: key, Env: "prod", Format: "text", Source: "human", Selector: map[string]string{"role": "edge"}}, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.Publish(ctx, store.NewVersion{Env: "prod", Key: key, Digest: digest, Signature: []byte("sig"), By: "ci"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetFirstVersion(ctx, "prod", key, digest, "alice"); err != nil {
		t.Fatal(err)
	}

	r := &rig{t: t, ca: must[*pki.CA](t)(pki.NewCA())}
	r.caPEM = must[pki.Pair](t)(r.ca.PEM()).CertPEM
	server := must[pki.Pair](t)(r.ca.IssueServer("127.0.0.1"))
	srv := httptest.NewUnstartedServer(stream.NewHub(st, blobs, 1000, time.Second, slog.New(slog.DiscardHandler)).Handler())
	tls, err := pki.ServerTLS(r.caPEM, server)
	if err != nil {
		t.Fatal(err)
	}
	srv.TLS, srv.EnableHTTP2 = tls, true
	srv.StartTLS()
	t.Cleanup(srv.CloseClientConnections)
	r.url = srv.URL

	edge := r.client(r.ca, "prod", "edge-1")
	m, err := r.hello(edge, "prod", "edge-1", "edge")
	if err != nil || m.GetAssignment().GetDigest() != digest {
		t.Fatalf("a matching server must get the stable version: %v %v", m, err)
	}
	if got, err := read(t, edge, key, digest); err != nil || got != content {
		t.Fatalf("read %q, %v", got, err)
	}

	_, err = r.hello(edge, "prod", "edge-2", "edge")
	wantCode(t, "claims another name", err, connect.CodePermissionDenied)

	staging := r.client(r.ca, "staging", "edge-1")
	_, err = r.hello(staging, "staging", "edge-1", "edge")
	wantCode(t, "same name, other environment", err, connect.CodePermissionDenied)
	_, err = read(t, staging, key, digest)
	wantCode(t, "staging reads production", err, connect.CodeNotFound)

	db := r.client(r.ca, "prod", "db-1")
	go func() { _, _ = r.hello(db, "prod", "db-1", "db") }() // registers; there is nothing to receive
	time.Sleep(200 * time.Millisecond)
	_, err = read(t, db, key, digest)
	wantCode(t, "a server the key is not meant for", err, connect.CodeNotFound)

	stranger := r.client(must[*pki.CA](t)(pki.NewCA()), "prod", "edge-1")
	if _, err := r.hello(stranger, "prod", "edge-1", "edge"); err == nil {
		t.Error("a certificate from another CA was accepted")
	}
}
