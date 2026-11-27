package modelproviders

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/providerauth"
	"github.com/jdpedrie/psmith/server/providerauth/authtest"
	"github.com/jdpedrie/psmith/server/store"
)

func newSignInService(t *testing.T) (*Service, *store.Queries, *authtest.Fake) {
	t.Helper()
	svc, q, _, _ := newTestService(t)
	fake := authtest.New(t)
	return svc.WithProviderAuth(fake.Manager()), q, fake
}

func startSignIn(t *testing.T, svc *Service, u store.User, kind, redirect string, providerID *string) *psmithv1.StartProviderSignInResponse {
	t.Helper()
	resp, err := svc.StartProviderSignIn(ctxAs(u), connect.NewRequest(&psmithv1.StartProviderSignInRequest{
		Kind: kind, RedirectUri: redirect, ProviderId: providerID,
	}))
	if err != nil {
		t.Fatalf("StartProviderSignIn: %v", err)
	}
	return resp.Msg
}

func chatGPTSignIn(t *testing.T, svc *Service, fake *authtest.Fake, u store.User) *psmithv1.UserModelProvider {
	t.Helper()
	start := startSignIn(t, svc, u, "chatgpt", "", nil)
	resp, err := svc.CompleteProviderSignIn(ctxAs(u), connect.NewRequest(&psmithv1.CompleteProviderSignInRequest{
		FlowId: start.FlowId, Callback: fake.Approve(t, start.AuthorizeUrl),
	}))
	if err != nil {
		t.Fatalf("CompleteProviderSignIn: %v", err)
	}
	return resp.Msg.Provider
}

func storedOAuth(t *testing.T, q *store.Queries, id string) (providerauth.OAuth, string) {
	t.Helper()
	row, err := q.GetUserModelProvider(context.Background(), uuid.MustParse(id))
	if err != nil {
		t.Fatal(err)
	}
	o, _ := providerauth.ReadOAuth(row.ConfigEncrypted)
	return o, string(row.ConfigEncrypted)
}

func TestSignIn_ChatGPTCreatesAProviderAndKeepsTheTokensServerSide(t *testing.T) {
	svc, q, fake := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	p := chatGPTSignIn(t, svc, fake, u)

	if p.Type != "openai-compatible" || p.Label != "ChatGPT" {
		t.Errorf("provider = %s %q", p.Type, p.Label)
	}
	if p.SignIn == nil || p.SignIn.Kind != "chatgpt" || p.SignIn.AccountEmail != "pat@example.com" || p.SignIn.NeedsSignIn || p.SignIn.ExpiresAt == nil {
		t.Errorf("sign_in = %+v", p.SignIn)
	}
	stored, raw := storedOAuth(t, q, p.Id)
	if stored.RefreshToken == "" || stored.IDToken == "" {
		t.Fatalf("tokens were not stored: %s", raw)
	}
	for _, secret := range []string{stored.RefreshToken, stored.IDToken, stored.ClientID, "api_key"} {
		if strings.Contains(string(p.Config), secret) {
			t.Errorf("the response config leaks %q: %s", secret, p.Config)
		}
	}
	if !strings.Contains(string(p.Config), `"preset_id":"chatgpt"`) {
		t.Errorf("config = %s", p.Config)
	}

	// Every read path redacts, not only the one that created it.
	list, err := svc.ListUserModelProviders(ctxAs(u), connect.NewRequest(&psmithv1.ListUserModelProvidersRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Msg.Providers) != 1 || strings.Contains(string(list.Msg.Providers[0].Config), stored.RefreshToken) || list.Msg.Providers[0].SignIn == nil {
		t.Errorf("list = %+v", list.Msg.Providers)
	}
}

func TestSignIn_OpenRouterStoresAnOrdinaryKey(t *testing.T) {
	svc, q, fake := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	start := startSignIn(t, svc, u, "openrouter", "http://localhost:43210/auth/callback", nil)
	resp, err := svc.CompleteProviderSignIn(ctxAs(u), connect.NewRequest(&psmithv1.CompleteProviderSignInRequest{
		FlowId: start.FlowId, Callback: fake.Approve(t, start.AuthorizeUrl),
	}))
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	p := resp.Msg.Provider
	if p.Label != "OpenRouter" || p.SignIn.GetKind() != "openrouter" || p.SignIn.ExpiresAt != nil {
		t.Errorf("provider = %q %+v", p.Label, p.SignIn)
	}
	_, raw := storedOAuth(t, q, p.Id)
	if !strings.Contains(raw, `"api_key":"sk-or-v1`) || !strings.Contains(raw, `"preset_id":"openrouter"`) {
		t.Errorf("stored config = %s", raw)
	}
}

func TestSignIn_AFlowCompletesOnce(t *testing.T) {
	svc, q, fake := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	start := startSignIn(t, svc, u, "chatgpt", "", nil)
	cb := fake.Approve(t, start.AuthorizeUrl)
	req := connect.NewRequest(&psmithv1.CompleteProviderSignInRequest{FlowId: start.FlowId, Callback: cb})
	if _, err := svc.CompleteProviderSignIn(ctxAs(u), req); err != nil {
		t.Fatal(err)
	}
	_, err := svc.CompleteProviderSignIn(ctxAs(u), req)
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("second Complete: %v", err)
	}
}

// A flow id is a capability for the user who started it. Another user who
// learns it must not be able to land that sign-in in their own account.
func TestSignIn_AnotherUsersFlowIsNotFound(t *testing.T) {
	svc, q, fake := newSignInService(t)
	pat, sam := mustUser(t, q, "pat", false), mustUser(t, q, "sam", false)
	start := startSignIn(t, svc, pat, "chatgpt", "", nil)
	cb := fake.Approve(t, start.AuthorizeUrl)
	_, err := svc.CompleteProviderSignIn(ctxAs(sam), connect.NewRequest(&psmithv1.CompleteProviderSignInRequest{FlowId: start.FlowId, Callback: cb}))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("err = %v, want NotFound", err)
	}
	list, _ := svc.ListUserModelProviders(ctxAs(sam), connect.NewRequest(&psmithv1.ListUserModelProvidersRequest{}))
	if len(list.Msg.Providers) != 0 {
		t.Error("the sign-in landed in the wrong account")
	}
}

func TestSignIn_SigningInAgainUpdatesTheSameProvider(t *testing.T) {
	svc, q, fake := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	p := chatGPTSignIn(t, svc, fake, u)
	before, _ := storedOAuth(t, q, p.Id)

	start := startSignIn(t, svc, u, "chatgpt", "", &p.Id)
	resp, err := svc.CompleteProviderSignIn(ctxAs(u), connect.NewRequest(&psmithv1.CompleteProviderSignInRequest{
		FlowId: start.FlowId, Callback: fake.Approve(t, start.AuthorizeUrl),
	}))
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if resp.Msg.Provider.Id != p.Id {
		t.Errorf("a second provider was created: %s", resp.Msg.Provider.Id)
	}
	after, raw := storedOAuth(t, q, p.Id)
	if after.RefreshToken == before.RefreshToken || after.ClientID != before.ClientID {
		t.Errorf("after = %+v", after)
	}
	if !strings.Contains(raw, `"preset_id":"chatgpt"`) {
		t.Errorf("the rest of the config was lost: %s", raw)
	}
	list, _ := svc.ListUserModelProviders(ctxAs(u), connect.NewRequest(&psmithv1.ListUserModelProvidersRequest{}))
	if len(list.Msg.Providers) != 1 {
		t.Errorf("providers = %d", len(list.Msg.Providers))
	}
}

func TestSignIn_SigningInAgainNeedsAProviderOfThatKindThatYouOwn(t *testing.T) {
	svc, q, fake := newSignInService(t)
	pat, sam := mustUser(t, q, "pat", false), mustUser(t, q, "sam", false)
	p := chatGPTSignIn(t, svc, fake, pat)

	_, err := svc.StartProviderSignIn(ctxAs(sam), connect.NewRequest(&psmithv1.StartProviderSignInRequest{Kind: "chatgpt", ProviderId: &p.Id}))
	if err == nil {
		t.Error("signing in again to someone else's provider was allowed")
	}
	_, err = svc.StartProviderSignIn(ctxAs(pat), connect.NewRequest(&psmithv1.StartProviderSignInRequest{Kind: "openrouter", ProviderId: &p.Id}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("wrong kind: %v", err)
	}
}

func TestSignIn_ASecondAccountGetsItsEmailInTheLabel(t *testing.T) {
	svc, q, fake := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	chatGPTSignIn(t, svc, fake, u)
	fake.Sub, fake.Email = "user-2", "sam@example.com"
	second := chatGPTSignIn(t, svc, fake, u)
	if second.Label != "ChatGPT (sam@example.com)" {
		t.Errorf("label = %q", second.Label)
	}
}

func TestSignIn_DeletingRevokesTheRefreshToken(t *testing.T) {
	svc, q, fake := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	p := chatGPTSignIn(t, svc, fake, u)
	stored, _ := storedOAuth(t, q, p.Id)
	if _, err := svc.DeleteUserModelProvider(ctxAs(u), connect.NewRequest(&psmithv1.DeleteUserModelProviderRequest{Id: p.Id})); err != nil {
		t.Fatal(err)
	}
	if len(fake.Revoked) != 1 || fake.Revoked[0] != stored.RefreshToken {
		t.Errorf("revoked = %v, want the stored refresh token", fake.Revoked)
	}
}

func TestSignIn_DeletingStillWorksWhenTheProviderCannotBeReached(t *testing.T) {
	svc, q, fake := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	p := chatGPTSignIn(t, svc, fake, u)
	fake.Server.Close()
	if _, err := svc.DeleteUserModelProvider(ctxAs(u), connect.NewRequest(&psmithv1.DeleteUserModelProviderRequest{Id: p.Id})); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := q.GetUserModelProvider(context.Background(), uuid.MustParse(p.Id)); err == nil {
		t.Error("the row is still there")
	}
}

func TestSignIn_AClientConfigPatchCannotOverwriteTheTokens(t *testing.T) {
	svc, q, fake := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	p := chatGPTSignIn(t, svc, fake, u)
	before, _ := storedOAuth(t, q, p.Id)
	// A client saving the form sends back the redacted config it was given.
	if _, err := svc.UpdateUserModelProvider(ctxAs(u), connect.NewRequest(&psmithv1.UpdateUserModelProviderRequest{Id: p.Id, Config: p.Config})); err != nil {
		t.Fatal(err)
	}
	after, raw := storedOAuth(t, q, p.Id)
	if after.RefreshToken != before.RefreshToken || !strings.Contains(raw, `"api_key":"access-`) {
		t.Errorf("saving the redacted config wiped the sign-in: %s", raw)
	}
}

func TestSignIn_TheHostIDIsMintedOnceAndReused(t *testing.T) {
	svc, q, fake := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	startSignIn(t, svc, u, "chatgpt", "", nil)
	startSignIn(t, svc, u, "chatgpt", "", nil)
	a := startSignIn(t, svc, u, "chatgpt", "", nil)
	fake.Approve(t, a.AuthorizeUrl)
	first, err := svc.hostID(context.Background())
	if err != nil || !strings.HasPrefix(first, "urn:uuid:") {
		t.Fatalf("hostID = %q, %v", first, err)
	}
	if got := fake.AuthorizeQueries[0].Get("ext_agent_host_id"); got != first {
		t.Errorf("authorize carried %q, want %q", got, first)
	}
}

func TestSignIn_WithoutAuthWiredTheRPCsSayUnimplemented(t *testing.T) {
	svc, q, _, _ := newTestService(t)
	u := mustUser(t, q, "pat", false)
	_, err := svc.StartProviderSignIn(ctxAs(u), connect.NewRequest(&psmithv1.StartProviderSignInRequest{Kind: "chatgpt"}))
	if connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("err = %v", err)
	}
}

func TestSignIn_TemplatesSayWhichProvidersOfferIt(t *testing.T) {
	svc, q, _ := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	resp, err := svc.ListProviderTemplates(ctxAs(u), connect.NewRequest(&psmithv1.ListProviderTemplatesRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*psmithv1.ProviderTemplate{}
	for _, tpl := range resp.Msg.Templates {
		got[tpl.GetPresetId()] = tpl
	}
	if tpl := got["chatgpt"]; tpl == nil || tpl.GetSignIn() != "chatgpt" || !tpl.SignInOnly {
		t.Errorf("chatgpt template = %+v", tpl)
	}
	if tpl := got["openrouter"]; tpl == nil || tpl.GetSignIn() != "openrouter" || tpl.SignInOnly {
		t.Errorf("openrouter template = %+v", tpl)
	}
	if tpl := got["openai"]; tpl == nil || tpl.GetSignIn() != "" {
		t.Errorf("openai template = %+v", tpl)
	}
}

// A provider signed in against a stand-in must never be left pointing at the
// real API: the next discovery would send a made-up token there.
func TestSignIn_AStandInsProvidersStayOnTheStandIn(t *testing.T) {
	svc, q, fake := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	p := chatGPTSignIn(t, svc, fake, u)
	_, raw := storedOAuth(t, q, p.Id)
	if !strings.Contains(raw, fake.Server.URL+"/chatgpt/api/v1") || strings.Contains(raw, "api.openai.com") {
		t.Fatalf("base_url is not the stand-in's: %s", raw)
	}
	resp, err := svc.DiscoverModels(ctxAs(u), connect.NewRequest(&psmithv1.DiscoverModelsRequest{UserModelProviderId: p.Id}))
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	var ids []string
	for _, m := range resp.Msg.Models {
		ids = append(ids, m.GetModelId())
	}
	if strings.Join(ids, ",") != "stand-in-large,stand-in-small" {
		t.Errorf("models = %v, want the stand-in's listed ones", ids)
	}
}

func TestSignIn_InProductionTheProviderUsesThePresetsAddress(t *testing.T) {
	svc, q, fake := newSignInService(t)
	svc.auth.Endpoints.ChatGPTAPIBase = ""
	u := mustUser(t, q, "pat", false)
	p := chatGPTSignIn(t, svc, fake, u)
	if _, raw := storedOAuth(t, q, p.Id); !strings.Contains(raw, `"base_url":"https://api.openai.com/v1"`) {
		t.Errorf("config = %s", raw)
	}
}
