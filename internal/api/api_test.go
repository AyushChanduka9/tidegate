package api_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	pb "tidegate/gen/tidegate/v1"
	"tidegate/gen/tidegate/v1/tidegatev1connect"
	"tidegate/internal/api"
	"tidegate/internal/store"
	"tidegate/internal/store/storetest"
)

func TestRoles(t *testing.T) {
	st, ctx := storetest.Open(t), t.Context()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for role, name := range map[store.Role]string{store.Viewer: "vera", store.Publisher: "ci", store.Approver: "alice"} {
		if err := st.PutToken(ctx, name, role, api.HashToken("token-of-"+name)); err != nil {
			t.Fatal(err)
		}
	}
	srv := &api.Server{Store: st, Log: slog.New(slog.DiscardHandler)}
	mux := http.NewServeMux()
	mux.Handle(tidegatev1connect.NewAdminServiceHandler(srv, connect.WithInterceptors(srv.Auth())))
	ts := httptest.NewServer(mux)
	defer ts.Close()
	client := tidegatev1connect.NewAdminServiceClient(ts.Client(), ts.URL)

	calls := map[string]func(context.Context, string) error{
		"list": func(ctx context.Context, tok string) error {
			return do(ctx, tok, client.ListKeys, &pb.ListKeysRequest{})
		},
		"pause": func(ctx context.Context, tok string) error {
			return do(ctx, tok, client.Pause, &pb.RolloutActionRequest{Id: 1, Reason: "x"})
		},
		"approve": func(ctx context.Context, tok string) error {
			return do(ctx, tok, client.Approve, &pb.RolloutActionRequest{Id: 1, Reason: "x"})
		},
		"unfreeze": func(ctx context.Context, tok string) error {
			return do(ctx, tok, client.Unfreeze, &pb.UnfreezeRequest{Env: "prod", Key: "a", Reason: "x"})
		},
		"key": func(ctx context.Context, tok string) error {
			return do(ctx, tok, client.PutKey, &pb.PutKeyRequest{DefinitionYaml: "{}"})
		},
	}
	may := map[string]string{"vera": "list", "ci": "list pause", "alice": "list pause approve unfreeze key"}
	for name, granted := range may {
		for call, f := range calls {
			denied := connect.CodeOf(f(ctx, "token-of-"+name)) == connect.CodePermissionDenied
			if want := !slices.Contains(strings.Fields(granted), call); denied != want {
				t.Errorf("%s calls %s: denied=%v, want %v", name, call, denied, want)
			}
		}
	}
	req := connect.NewRequest(&pb.WhoAmIRequest{})
	req.Header().Set("Authorization", "Bearer token-of-ci")
	if me, err := client.WhoAmI(ctx, req); err != nil || me.Msg.Name != "ci" || me.Msg.Role != "publisher" {
		t.Errorf("WhoAmI: %v, %v", me, err)
	}
	for _, tok := range []string{"", "wrong"} {
		if err := calls["list"](ctx, tok); connect.CodeOf(err) != connect.CodeUnauthenticated {
			t.Errorf("token %q: %v", tok, err)
		}
	}
}

func do[Req, Resp any](ctx context.Context, token string, f func(context.Context, *connect.Request[Req]) (*connect.Response[Resp], error), msg *Req) error {
	r := connect.NewRequest(msg)
	r.Header().Set("Authorization", "Bearer "+token)
	_, err := f(ctx, r)
	return err
}
