package modelproviders

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/events"
	"github.com/jdpedrie/psmith/server/providerauth"
	openaidriver "github.com/jdpedrie/psmith/server/providers/openai"
	"github.com/jdpedrie/psmith/server/store"
)

const hostIDSetting = "provider_sign_in_host_id"

// hostID returns this psmithd's stable identifier for provider sign-in,
// minting it on first use. Insert-if-absent then read, so two first sign-ins
// racing agree on one value.
func (s *Service) hostID(ctx context.Context) (string, error) {
	v, err := s.queries.GetServerSetting(ctx, hostIDSetting)
	if err == nil {
		return v, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	if err := s.queries.InsertServerSettingIfAbsent(ctx, store.InsertServerSettingIfAbsentParams{
		Key:   hostIDSetting,
		Value: "urn:uuid:" + uuid.NewString(),
	}); err != nil {
		return "", err
	}
	return s.queries.GetServerSetting(ctx, hostIDSetting)
}

func (s *Service) StartProviderSignIn(ctx context.Context, req *connect.Request[psmithv1.StartProviderSignInRequest]) (*connect.Response[psmithv1.StartProviderSignInResponse], error) {
	u := auth.MustFromContext(ctx)
	if s.auth == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, errors.New("provider sign-in is not set up on this server"))
	}
	params := providerauth.StartParams{
		Kind:        req.Msg.GetKind(),
		UserID:      u.ID,
		RedirectURI: req.Msg.GetRedirectUri(),
	}
	if id := req.Msg.GetProviderId(); id != "" {
		row, err := s.loadOwnedProvider(ctx, id)
		if err != nil {
			return nil, err
		}
		cfg, err := s.resolveProviderConfig(row)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		prev, ok := providerauth.ReadOAuth(cfg)
		if !ok || prev.Kind != params.Kind {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("that provider wasn't connected by this kind of sign-in"))
		}
		params.ProviderID = row.ID
		params.Previous = prev
	}
	if params.Kind == providerauth.KindChatGPT {
		host, err := s.hostID(ctx)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		params.HostID = host
	}
	flow, authorizeURL, err := s.auth.Start(params)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	return connect.NewResponse(&psmithv1.StartProviderSignInResponse{
		FlowId:       flow.ID,
		AuthorizeUrl: authorizeURL,
		RedirectUri:  flow.RedirectURI,
		ExpiresAt:    timestamppb.New(flow.ExpiresAt),
	}), nil
}

func (s *Service) CompleteProviderSignIn(ctx context.Context, req *connect.Request[psmithv1.CompleteProviderSignInRequest]) (*connect.Response[psmithv1.CompleteProviderSignInResponse], error) {
	u := auth.MustFromContext(ctx)
	if s.auth == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, errors.New("provider sign-in is not set up on this server"))
	}
	flow, err := s.auth.Take(req.Msg.GetFlowId())
	if err != nil || flow.UserID != u.ID {
		// Someone else's flow id is reported as an expired one: which
		// flows exist is nobody else's business.
		return nil, connect.NewError(connect.CodeNotFound, providerauth.ErrFlowNotFound)
	}
	row, err := s.FinishSignIn(ctx, flow, req.Msg.GetCallback())
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}
	return connect.NewResponse(&psmithv1.CompleteProviderSignInResponse{Provider: s.storeProviderToProto(row)}), nil
}

// FinishSignIn exchanges what the redirect carried and stores the result on
// the flow's provider, creating it when the flow names none. The caller has
// already taken the flow, which is what authorizes acting as its user: the
// web callback gets here from the redirect's state, without a session.
func (s *Service) FinishSignIn(ctx context.Context, flow *providerauth.Flow, callback string) (store.UserModelProvider, error) {
	res, err := s.auth.Complete(ctx, flow, callback)
	if err != nil {
		return store.UserModelProvider{}, err
	}
	if flow.ProviderID != uuid.Nil {
		return s.updateSignedInProvider(ctx, flow, res)
	}
	return s.createSignedInProvider(ctx, flow, res)
}

// signInPreset is the preset a sign-in kind lands in, its label, and the
// models.dev provider whose metadata describes its models.
func signInPreset(kind string) (preset openaidriver.PresetID, label, catalogID string) {
	if kind == providerauth.KindChatGPT {
		return openaidriver.PresetChatGPT, "ChatGPT", "openai"
	}
	return openaidriver.PresetOpenRouter, "OpenRouter", "openrouter"
}

func (s *Service) createSignedInProvider(ctx context.Context, flow *providerauth.Flow, res providerauth.Result) (store.UserModelProvider, error) {
	preset, label, catalogID := signInPreset(flow.Kind)
	baseURL := openaidriver.PresetByID(preset).BaseURL
	if override := s.auth.Endpoints.APIBase(flow.Kind); override != "" {
		baseURL = override
	}
	base, _ := json.Marshal(map[string]string{
		"preset_id":           string(preset),
		"base_url":            baseURL,
		"catalog_provider_id": catalogID,
	})
	cfg, err := providerauth.WriteResult(base, res.APIKey, res.OAuth)
	if err != nil {
		return store.UserModelProvider{}, err
	}
	enc, err := s.cipher.Encrypt(cfg)
	if err != nil {
		return store.UserModelProvider{}, fmt.Errorf("encrypt provider config: %w", err)
	}
	// Labels are unique per user and type. A second account gets its email
	// in the label; a third sign-in of the same account gets a number.
	labels := []string{label}
	if res.OAuth.AccountEmail != "" {
		labels = append(labels, fmt.Sprintf("%s (%s)", label, res.OAuth.AccountEmail))
	}
	for i := 2; i <= 9; i++ {
		labels = append(labels, fmt.Sprintf("%s %d", label, i))
	}
	var lastErr error
	for _, l := range labels {
		id, err := uuid.NewV7()
		if err != nil {
			return store.UserModelProvider{}, err
		}
		row, err := s.queries.CreateUserModelProvider(ctx, store.CreateUserModelProviderParams{
			ID:              id,
			UserID:          flow.UserID,
			Type:            "openai-compatible",
			Label:           l,
			ConfigEncrypted: enc,
		})
		if err == nil {
			s.publishProviderEvent(ctx, flow.UserID, row.ID, events.ProviderChangeCreated)
			return row, nil
		}
		lastErr = err
		if !isUniqueViolation(err) {
			break
		}
	}
	// The sign-in succeeded upstream and we couldn't keep it. Don't leave
	// a refresh token alive that nothing will ever use.
	if rerr := s.auth.Revoke(ctx, res.OAuth); rerr != nil {
		s.logger.Warn("revoke sign-in after failed provider create", "error", rerr)
	}
	return store.UserModelProvider{}, fmt.Errorf("save the provider: %w", lastErr)
}

func (s *Service) updateSignedInProvider(ctx context.Context, flow *providerauth.Flow, res providerauth.Result) (store.UserModelProvider, error) {
	row, err := s.queries.GetUserModelProvider(ctx, flow.ProviderID)
	if err != nil || row.UserID != flow.UserID {
		return store.UserModelProvider{}, errors.New("the provider being signed in again no longer exists")
	}
	cfg, err := s.resolveProviderConfig(row)
	if err != nil {
		return store.UserModelProvider{}, err
	}
	cfg, err = providerauth.WriteResult(cfg, res.APIKey, res.OAuth)
	if err != nil {
		return store.UserModelProvider{}, err
	}
	enc, err := s.cipher.Encrypt(cfg)
	if err != nil {
		return store.UserModelProvider{}, fmt.Errorf("encrypt provider config: %w", err)
	}
	if err := s.queries.UpdateUserModelProviderEncryptedConfig(ctx, store.UpdateUserModelProviderEncryptedConfigParams{
		ID:              row.ID,
		ConfigEncrypted: enc,
	}); err != nil {
		return store.UserModelProvider{}, err
	}
	s.publishProviderEvent(ctx, flow.UserID, row.ID, events.ProviderChangeUpdated)
	return s.queries.GetUserModelProvider(ctx, row.ID)
}

// revokeSignIn tells the provider to forget a signed-in provider's tokens
// before the row is deleted. Best effort: a provider we can't reach must not
// make the row undeletable.
func (s *Service) revokeSignIn(ctx context.Context, row store.UserModelProvider) {
	if s.auth == nil {
		return
	}
	cfg, err := s.resolveProviderConfig(row)
	if err != nil {
		return
	}
	o, ok := providerauth.ReadOAuth(cfg)
	if !ok {
		return
	}
	if err := s.auth.Revoke(ctx, o); err != nil {
		s.logger.Warn("revoke provider sign-in on delete", "provider_id", row.ID, "error", err)
	}
}

// signInProto is the client-safe view of a config's sign-in state.
func signInProto(cfg []byte) *psmithv1.ProviderSignIn {
	o, ok := providerauth.ReadOAuth(cfg)
	if !ok {
		return nil
	}
	out := &psmithv1.ProviderSignIn{
		Kind:         o.Kind,
		AccountEmail: o.AccountEmail,
		NeedsSignIn:  o.NeedsSignIn,
	}
	if !o.ExpiresAt.IsZero() {
		out.ExpiresAt = timestamppb.New(o.ExpiresAt)
	}
	return out
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
