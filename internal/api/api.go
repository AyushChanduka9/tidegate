// Package api serves people, CI and the dashboard.
package api

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "tidegate/gen/tidegate/v1"
	"tidegate/gen/tidegate/v1/tidegatev1connect"
	"tidegate/internal/blob"
	"tidegate/internal/engine"
	"tidegate/internal/guard"
	"tidegate/internal/keydef"
	"tidegate/internal/rollout"
	"tidegate/internal/signing"
	"tidegate/internal/store"
	"tidegate/internal/textdiff"
)

// MaxContent bounds one published file.
const MaxContent = 16 << 20

type Server struct {
	Store  *store.Store
	Blobs  blob.Store
	Engine *engine.Engine
	Key    ed25519.PrivateKey
	Log    *slog.Logger
}

var _ tidegatev1connect.AdminServiceHandler = (*Server)(nil)

// --- authentication ---

type caller struct {
	name string
	role store.Role
}
type callerKey struct{}

func who(ctx context.Context) string { return ctx.Value(callerKey{}).(caller).name }

// allowed lists who may call what. Publishers may pause and abort: stopping is
// always the safe direction. Changing a key is for approvers, because a
// publisher who can edit guards could wave through their own change.
var allowed = map[string][]store.Role{
	tidegatev1connect.AdminServicePublishProcedure:           {store.Publisher, store.Approver},
	tidegatev1connect.AdminServicePauseProcedure:             {store.Publisher, store.Approver},
	tidegatev1connect.AdminServiceAbortProcedure:             {store.Publisher, store.Approver},
	tidegatev1connect.AdminServicePutKeyProcedure:            {store.Approver},
	tidegatev1connect.AdminServiceSetFirstVersionProcedure:   {store.Approver},
	tidegatev1connect.AdminServiceApproveProcedure:           {store.Approver},
	tidegatev1connect.AdminServiceResumeProcedure:            {store.Approver},
	tidegatev1connect.AdminServiceUnfreezeProcedure:          {store.Approver},
	tidegatev1connect.AdminServiceReleaseQuarantineProcedure: {store.Approver},
}

var readOnly = map[string]bool{
	tidegatev1connect.AdminServiceWhoAmIProcedure:        true,
	tidegatev1connect.AdminServiceListKeysProcedure:      true,
	tidegatev1connect.AdminServiceGetKeyProcedure:        true,
	tidegatev1connect.AdminServiceGetContentProcedure:    true,
	tidegatev1connect.AdminServiceGetRolloutProcedure:    true,
	tidegatev1connect.AdminServiceListRolloutsProcedure:  true,
	tidegatev1connect.AdminServiceListInstancesProcedure: true,
	tidegatev1connect.AdminServiceWatchEventsProcedure:   true,
}

func HashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

func (s *Server) authenticate(ctx context.Context, procedure, header string) (context.Context, error) {
	token, ok := strings.CutPrefix(header, "Bearer ")
	if !ok || token == "" {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("missing bearer token"))
	}
	name, role, err := s.Store.LookupToken(ctx, HashToken(token))
	if errors.Is(err, store.ErrNotFound) {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("unknown token"))
	} else if err != nil {
		return nil, s.fail(err)
	}
	ok = readOnly[procedure]
	for _, r := range allowed[procedure] {
		ok = ok || r == role
	}
	if !ok { // a procedure missing from both lists ends up here too
		return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("role %s may not do this", role))
	}
	return context.WithValue(ctx, callerKey{}, caller{name, role}), nil
}

type authInterceptor struct{ s *Server }

func (s *Server) Auth() connect.Interceptor { return authInterceptor{s} }

func (a authInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		ctx, err := a.s.authenticate(ctx, req.Spec().Procedure, req.Header().Get("Authorization"))
		if err != nil {
			return nil, err
		}
		return next(ctx, req)
	}
}

func (a authInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (a authInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, c connect.StreamingHandlerConn) error {
		ctx, err := a.s.authenticate(ctx, c.Spec().Procedure, c.RequestHeader().Get("Authorization"))
		if err != nil {
			return err
		}
		return next(ctx, c)
	}
}

// fail maps internal errors to codes. Unknown ones are logged, not leaked.
func (s *Server) fail(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrNotFound):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrStale):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, engine.ErrOwnChange):
		return connect.NewError(connect.CodePermissionDenied, err)
	case errors.Is(err, context.Canceled):
		return connect.NewError(connect.CodeCanceled, err)
	}
	s.Log.Error("request failed", "err", err)
	return connect.NewError(connect.CodeUnavailable, errors.New("the control plane cannot reach its storage, nothing was changed"))
}

func invalid(format string, a ...any) error {
	return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf(format, a...))
}

// --- keys ---

func (s *Server) WhoAmI(ctx context.Context, _ *connect.Request[pb.WhoAmIRequest]) (*connect.Response[pb.WhoAmIResponse], error) {
	c := ctx.Value(callerKey{}).(caller)
	return connect.NewResponse(&pb.WhoAmIResponse{Name: c.name, Role: string(c.role)}), nil
}

func (s *Server) PutKey(ctx context.Context, req *connect.Request[pb.PutKeyRequest]) (*connect.Response[pb.PutKeyResponse], error) {
	def, err := keydef.Parse([]byte(req.Msg.DefinitionYaml))
	if err != nil {
		return nil, invalid("%w", err)
	}
	if def.Guards.SchemaInline != "" {
		if err := guard.ValidateSchema(def.Guards.SchemaInline); err != nil {
			return nil, invalid("guards.schema: %w", err)
		}
	}
	if err := s.Store.PutKey(ctx, def, who(ctx)); err != nil {
		return nil, s.fail(err)
	}
	return connect.NewResponse(&pb.PutKeyResponse{Env: def.Env, Key: def.Key}), nil
}

func summary(k store.Key) *pb.KeySummary {
	return &pb.KeySummary{Env: k.Def.Env, Key: k.Def.Key, Source: k.Def.Source, Owner: k.Def.Owner,
		StableDigest: k.StableDigest, FrozenReason: k.FrozenReason, Outcomes: k.Outcomes, ActiveRolloutId: k.ActiveRollout}
}

func (s *Server) ListKeys(ctx context.Context, req *connect.Request[pb.ListKeysRequest]) (*connect.Response[pb.ListKeysResponse], error) {
	keys, err := s.Store.ListKeys(ctx, req.Msg.Env)
	if err != nil {
		return nil, s.fail(err)
	}
	out := &pb.ListKeysResponse{}
	for _, k := range keys {
		out.Keys = append(out.Keys, summary(k))
	}
	return connect.NewResponse(out), nil
}

func (s *Server) GetKey(ctx context.Context, req *connect.Request[pb.GetKeyRequest]) (*connect.Response[pb.GetKeyResponse], error) {
	k, err := s.Store.GetKey(ctx, req.Msg.Env, req.Msg.Key)
	if err != nil {
		return nil, s.fail(err)
	}
	versions, err := s.Store.ListVersions(ctx, k.ID, 50)
	if err != nil {
		return nil, s.fail(err)
	}
	def, _ := json.Marshal(k.Def)
	out := &pb.GetKeyResponse{Summary: summary(k), DefinitionJson: string(def)}
	for _, v := range versions {
		out.Versions = append(out.Versions, &pb.Version{Digest: v.Digest, SizeBytes: v.SizeBytes, PublishedBy: v.PublishedBy,
			Quarantined: v.Quarantined, CreatedAt: timestamppb.New(v.CreatedAt)})
	}
	return connect.NewResponse(out), nil
}

// --- versions ---

func (s *Server) Publish(ctx context.Context, req *connect.Request[pb.PublishRequest]) (*connect.Response[pb.PublishResponse], error) {
	m := req.Msg
	if len(m.Content) == 0 {
		return nil, invalid("content is empty")
	}
	if len(m.Content) > MaxContent {
		return nil, invalid("content is %d bytes, the limit is %d", len(m.Content), MaxContent)
	}
	if _, err := s.Store.GetKey(ctx, m.Env, m.Key); err != nil {
		return nil, s.fail(err)
	}
	digest := signing.Digest(m.Content)
	// The blob goes first: a row must never point at content that is missing.
	if err := s.Blobs.Put(ctx, digest, m.Content); err != nil {
		return nil, s.fail(err)
	}
	outcome, id, err := s.Store.Publish(ctx, store.NewVersion{Env: m.Env, Key: m.Key, Digest: digest, Size: int64(len(m.Content)),
		Signature: signing.Sign(s.Key, m.Env, m.Key, digest), By: who(ctx), EmergencyReason: strings.TrimSpace(m.EmergencyReason)})
	if err != nil {
		return nil, s.fail(err)
	}
	s.Engine.Wake()
	out := &pb.PublishResponse{Digest: digest, RolloutId: id}
	switch outcome {
	case store.Queued:
		out.Outcome, out.Message = pb.PublishResponse_OUTCOME_QUEUED, "rollout queued"
	case store.Unchanged:
		out.Outcome, out.Message = pb.PublishResponse_OUTCOME_UNCHANGED, "this version is already stable or on its way"
	case store.KeyFrozen:
		out.Outcome, out.Message = pb.PublishResponse_OUTCOME_KEY_FROZEN, "recorded, but the key is frozen until a person unfreezes it"
	case store.Quarantined:
		out.Outcome, out.Message = pb.PublishResponse_OUTCOME_QUARANTINED, "this exact version was rolled back before; release it from quarantine first"
	case store.NeedsFirstVersion:
		out.Outcome, out.Message = pb.PublishResponse_OUTCOME_NEEDS_FIRST_VERSION, "recorded; an approver has to set the key's first version"
	}
	return connect.NewResponse(out), nil
}

func (s *Server) SetFirstVersion(ctx context.Context, req *connect.Request[pb.SetFirstVersionRequest]) (*connect.Response[pb.SetFirstVersionResponse], error) {
	m := req.Msg
	k, err := s.Store.GetKey(ctx, m.Env, m.Key)
	if err != nil {
		return nil, s.fail(err)
	}
	content, err := s.content(ctx, m.Env, m.Key, m.Digest)
	if err != nil {
		return nil, err
	}
	if err := guard.Check(k.Def, content, nil); err != nil {
		return nil, invalid("guards: %w", err)
	}
	if err := s.Store.SetFirstVersion(ctx, m.Env, m.Key, m.Digest, who(ctx)); err != nil {
		return nil, s.fail(err)
	}
	return connect.NewResponse(&pb.SetFirstVersionResponse{}), nil
}

func (s *Server) content(ctx context.Context, env, key, digest string) ([]byte, error) {
	ok, err := s.Store.HasVersion(ctx, env, key, digest)
	if err != nil {
		return nil, s.fail(err)
	}
	if !ok {
		return nil, s.fail(store.ErrNotFound)
	}
	data, err := s.Blobs.Get(ctx, digest)
	return data, s.fail(err)
}

func (s *Server) GetContent(ctx context.Context, req *connect.Request[pb.GetContentRequest]) (*connect.Response[pb.GetContentResponse], error) {
	data, err := s.content(ctx, req.Msg.Env, req.Msg.Key, req.Msg.Digest)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&pb.GetContentResponse{Content: data}), nil
}

// --- rollouts ---

func toRollout(r *store.Rollout) *pb.Rollout {
	out := &pb.Rollout{Id: r.ID, Env: r.Def.Env, Key: r.Def.Key, FromDigest: r.FromDigest, ToDigest: r.ToDigest, State: string(r.State),
		Profile: r.Profile, CurrentWave: int32(r.CurrentWave), Waves: int32(r.Waves), WavePhase: string(r.Phase), Reason: r.Reason,
		PublishedBy: r.PublishedBy, RiskJson: string(r.Risk), CreatedAt: timestamppb.New(r.CreatedAt),
		PhaseStarted: timestamppb.New(r.PhaseStarted), BakeMs: r.Bake.Milliseconds()}
	if r.FinishedAt != nil {
		out.FinishedAt = timestamppb.New(*r.FinishedAt)
	}
	return out
}

func toEvents(in []store.Event) []*pb.Event {
	out := make([]*pb.Event, len(in))
	for i, e := range in {
		out[i] = &pb.Event{Id: e.ID, RolloutId: e.RolloutID, Actor: e.Actor, Kind: e.Kind, DataJson: string(e.Data), CreatedAt: timestamppb.New(e.CreatedAt)}
	}
	return out
}

func (s *Server) GetRollout(ctx context.Context, req *connect.Request[pb.GetRolloutRequest]) (*connect.Response[pb.GetRolloutResponse], error) {
	r, err := s.Store.LoadRollout(ctx, req.Msg.Id)
	if err != nil {
		return nil, s.fail(err)
	}
	events, err := s.Store.RolloutEvents(ctx, r.ID)
	if err != nil {
		return nil, s.fail(err)
	}
	from, err := s.Blobs.Get(ctx, r.FromDigest)
	if err != nil {
		return nil, s.fail(err)
	}
	to, err := s.Blobs.Get(ctx, r.ToDigest)
	if err != nil {
		return nil, s.fail(err)
	}
	out := &pb.GetRolloutResponse{Rollout: toRollout(r), Events: toEvents(events), Diff: textdiff.Diff(from, to)}
	for _, t := range r.Targets {
		out.Targets = append(out.Targets, &pb.Target{InstanceId: t.InstanceID, Stratum: t.Stratum, Wave: int32(t.Wave),
			Status: string(t.Status), Reason: r.Reasons[t.InstanceID]})
	}
	return connect.NewResponse(out), nil
}

func (s *Server) ListRollouts(ctx context.Context, req *connect.Request[pb.ListRolloutsRequest]) (*connect.Response[pb.ListRolloutsResponse], error) {
	limit := int(req.Msg.Limit)
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	list, err := s.Store.ListRollouts(ctx, req.Msg.Env, req.Msg.Key, limit)
	if err != nil {
		return nil, s.fail(err)
	}
	out := &pb.ListRolloutsResponse{}
	for _, r := range list {
		out.Rollouts = append(out.Rollouts, toRollout(r))
	}
	return connect.NewResponse(out), nil
}

type actionReq = *connect.Request[pb.RolloutActionRequest]
type actionResp = *connect.Response[pb.RolloutActionResponse]

func (s *Server) act(ctx context.Context, a rollout.Action, req actionReq) (actionResp, error) {
	state, err := s.Engine.Act(ctx, req.Msg.Id, a, who(ctx), req.Msg.Reason)
	if err != nil {
		return nil, s.fail(err)
	}
	return connect.NewResponse(&pb.RolloutActionResponse{State: string(state)}), nil
}

func (s *Server) Approve(ctx context.Context, r actionReq) (actionResp, error) {
	return s.act(ctx, rollout.Approve, r)
}
func (s *Server) Pause(ctx context.Context, r actionReq) (actionResp, error) {
	return s.act(ctx, rollout.Pause, r)
}
func (s *Server) Resume(ctx context.Context, r actionReq) (actionResp, error) {
	return s.act(ctx, rollout.Resume, r)
}
func (s *Server) Abort(ctx context.Context, r actionReq) (actionResp, error) {
	return s.act(ctx, rollout.Abort, r)
}

func (s *Server) Unfreeze(ctx context.Context, req *connect.Request[pb.UnfreezeRequest]) (*connect.Response[pb.UnfreezeResponse], error) {
	m := req.Msg
	if strings.TrimSpace(m.Reason) == "" {
		return nil, invalid("a reason is required")
	}
	if err := s.Store.Unfreeze(ctx, m.Env, m.Key, m.Reason, who(ctx)); err != nil {
		return nil, s.fail(err)
	}
	return connect.NewResponse(&pb.UnfreezeResponse{}), nil
}

func (s *Server) ReleaseQuarantine(ctx context.Context, req *connect.Request[pb.ReleaseQuarantineRequest]) (*connect.Response[pb.ReleaseQuarantineResponse], error) {
	m := req.Msg
	if strings.TrimSpace(m.Reason) == "" {
		return nil, invalid("a reason is required")
	}
	if err := s.Store.ReleaseQuarantine(ctx, m.Env, m.Key, m.Digest, m.Reason, who(ctx)); err != nil {
		return nil, s.fail(err)
	}
	return connect.NewResponse(&pb.ReleaseQuarantineResponse{}), nil
}

// --- fleet ---

func (s *Server) ListInstances(ctx context.Context, req *connect.Request[pb.ListInstancesRequest]) (*connect.Response[pb.ListInstancesResponse], error) {
	m := req.Msg
	var k store.Key
	if m.Key != "" {
		var err error
		if k, err = s.Store.GetKey(ctx, m.Env, m.Key); err != nil {
			return nil, s.fail(err)
		}
	}
	list, err := s.Store.ListInstances(ctx, m.Env, k.ID, k.ActiveRollout)
	if err != nil {
		return nil, s.fail(err)
	}
	out := &pb.ListInstancesResponse{}
	for _, i := range list {
		v := &pb.Instance{Id: i.ID, Labels: i.Labels, Online: i.Online, AssignedDigest: i.AssignedDigest, TargetStatus: i.TargetStatus, Wave: int32(i.Wave)}
		if k.Def != nil {
			v.Stratum = k.Def.Stratum(i.Labels)
		}
		out.Instances = append(out.Instances, v)
	}
	return connect.NewResponse(out), nil
}

func (s *Server) WatchEvents(ctx context.Context, req *connect.Request[pb.WatchEventsRequest], stream *connect.ServerStream[pb.Event]) error {
	after := req.Msg.AfterId
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		events, err := s.Store.EventsAfter(ctx, req.Msg.Env, req.Msg.Key, after)
		if err != nil {
			return s.fail(err)
		}
		for _, e := range toEvents(events) {
			if err := stream.Send(e); err != nil {
				return err
			}
			after = e.Id
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}
