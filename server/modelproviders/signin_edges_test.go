package modelproviders

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/providerauth/authtest"
	"github.com/jdpedrie/psmith/server/store"
)

func newSignInServiceWithPool(t *testing.T) (*Service, *store.Queries, *authtest.Fake, *pgxpool.Pool) {
	t.Helper()
	svc, q, _, pool := newStubService(t)
	fake := authtest.New(t)
	return svc.WithProviderAuth(fake.Manager()), q, fake, pool
}

func completeSignIn(svc *Service, u store.User, flowID, callback string) (*psmithv1.UserModelProvider, error) {
	resp, err := svc.CompleteProviderSignIn(ctxAs(u), connect.NewRequest(&psmithv1.CompleteProviderSignInRequest{
		FlowId: flowID, Callback: callback,
	}))
	if err != nil {
		return nil, err
	}
	return resp.Msg.Provider, nil
}

func TestSignIn_CompletingWithoutAuthWiredSaysUnimplemented(t *testing.T) {
	svc, q, _, _ := newStubService(t)
	u := mustUser(t, q, "pat", false)
	_, err := completeSignIn(svc, u, "any-flow", "any-code")
	assertCode(t, err, connect.CodeUnimplemented)
}

func TestSignIn_StartRejectsWhatTheProviderWouldRefuse(t *testing.T) {
	svc, q, _ := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	cases := map[string]*psmithv1.StartProviderSignInRequest{
		"unknown kind":                {Kind: "github"},
		"chatgpt redirect off-host":   {Kind: "chatgpt", RedirectUri: "https://example.com/auth/callback"},
		"openrouter redirect garbage": {Kind: "openrouter", RedirectUri: "not a url"},
	}
	for name, req := range cases {
		_, err := svc.StartProviderSignIn(ctxAs(u), connect.NewRequest(req))
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: err = %v, want InvalidArgument", name, err)
		}
	}
}

func TestSignIn_StartFailsWhenTheHostIDCannotBeRead(t *testing.T) {
	svc, q, _, pool := newSignInServiceWithPool(t)
	u := mustUser(t, q, "pat", false)
	dropTable(t, pool, "server_settings")
	_, err := svc.StartProviderSignIn(ctxAs(u), connect.NewRequest(&psmithv1.StartProviderSignInRequest{Kind: "chatgpt"}))
	assertCode(t, err, connect.CodeInternal)
}

func TestSignIn_StartFailsWhenTheHostIDCannotBeMinted(t *testing.T) {
	svc, q, _, pool := newSignInServiceWithPool(t)
	u := mustUser(t, q, "pat", false)
	refuseWrites(t, pool, "server_settings", "INSERT", "")
	_, err := svc.StartProviderSignIn(ctxAs(u), connect.NewRequest(&psmithv1.StartProviderSignInRequest{Kind: "chatgpt"}))
	assertCode(t, err, connect.CodeInternal)
	// OpenRouter needs no host id, so it is unaffected.
	startSignIn(t, svc, u, "openrouter", "", nil)
}

func TestSignIn_SigningInAgainNeedsAReadableConfig(t *testing.T) {
	svc, q, fake := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	p := chatGPTSignIn(t, svc, fake, u)
	svc.cipher = brokenCipher{decryptErr: errors.New("wrong master key")}
	_, err := svc.StartProviderSignIn(ctxAs(u), connect.NewRequest(&psmithv1.StartProviderSignInRequest{Kind: "chatgpt", ProviderId: &p.Id}))
	assertCode(t, err, connect.CodeInternal)
}

func TestSignIn_ADeclinedSignInCreatesNothing(t *testing.T) {
	svc, q, fake := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	fake.DenyAuthorize = true
	start := startSignIn(t, svc, u, "chatgpt", "", nil)
	_, err := completeSignIn(svc, u, start.FlowId, fake.Approve(t, start.AuthorizeUrl))
	assertCode(t, err, connect.CodeFailedPrecondition)
	if !strings.Contains(err.Error(), "cancelled") {
		t.Errorf("err = %v, want it to say the sign-in was cancelled", err)
	}
	rows, _ := q.ListUserModelProvidersByUser(context.Background(), u.ID)
	if len(rows) != 0 {
		t.Errorf("a declined sign-in created %d providers", len(rows))
	}
}

func TestSignIn_SigningInAgainFailsWhenTheProviderIsGone(t *testing.T) {
	svc, q, fake := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	p := chatGPTSignIn(t, svc, fake, u)
	start := startSignIn(t, svc, u, "chatgpt", "", &p.Id)
	if err := q.DeleteUserModelProvider(context.Background(), uuid.MustParse(p.Id)); err != nil {
		t.Fatal(err)
	}
	_, err := completeSignIn(svc, u, start.FlowId, fake.Approve(t, start.AuthorizeUrl))
	assertCode(t, err, connect.CodeFailedPrecondition)
	if !strings.Contains(err.Error(), "no longer exists") {
		t.Errorf("err = %v", err)
	}
	rows, _ := q.ListUserModelProvidersByUser(context.Background(), u.ID)
	if len(rows) != 0 {
		t.Errorf("signing in again recreated the deleted provider: %+v", rows)
	}
}

// Whatever goes wrong between the provider approving a second sign-in and the
// new tokens being stored, the tokens already on the row must survive.
func TestSignIn_SigningInAgainKeepsTheOldTokensWhenTheNewOnesCannotBeStored(t *testing.T) {
	svc, q, fake, pool := newSignInServiceWithPool(t)
	u := mustUser(t, q, "pat", false)
	p := chatGPTSignIn(t, svc, fake, u)
	before, _ := storedOAuth(t, q, p.Id)
	working := svc.cipher

	attempt := func(name string, sabotage func()) {
		t.Helper()
		start := startSignIn(t, svc, u, "chatgpt", "", &p.Id)
		callback := fake.Approve(t, start.AuthorizeUrl)
		sabotage()
		_, err := completeSignIn(svc, u, start.FlowId, callback)
		svc.cipher = working
		if connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Errorf("%s: err = %v, want FailedPrecondition", name, err)
		}
		after, raw := storedOAuth(t, q, p.Id)
		if after.RefreshToken != before.RefreshToken {
			t.Errorf("%s: stored refresh token changed: %s", name, raw)
		}
	}
	attempt("config cannot be decrypted", func() { svc.cipher = brokenCipher{decryptErr: errors.New("wrong master key")} })
	attempt("config cannot be encrypted", func() { svc.cipher = brokenCipher{encryptErr: errors.New("hsm offline")} })
	attempt("row cannot be written", func() { refuseWrites(t, pool, "user_model_providers", "UPDATE", "") })
}

func TestSignIn_SigningInAgainRefusesAConfigThatIsNotAnObject(t *testing.T) {
	svc, q, fake := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	p := chatGPTSignIn(t, svc, fake, u)
	start := startSignIn(t, svc, u, "chatgpt", "", &p.Id)
	if err := q.UpdateUserModelProviderEncryptedConfig(context.Background(), store.UpdateUserModelProviderEncryptedConfigParams{
		ID: uuid.MustParse(p.Id), ConfigEncrypted: []byte(`["corrupted"]`),
	}); err != nil {
		t.Fatal(err)
	}
	_, err := completeSignIn(svc, u, start.FlowId, fake.Approve(t, start.AuthorizeUrl))
	assertCode(t, err, connect.CodeFailedPrecondition)
	if _, raw := storedOAuth(t, q, p.Id); raw != `["corrupted"]` {
		t.Errorf("config = %s, want it left for a human to look at", raw)
	}
}

func TestSignIn_AFirstSignInThatCannotBeEncryptedCreatesNothing(t *testing.T) {
	svc, q, fake := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	svc.cipher = brokenCipher{encryptErr: errors.New("hsm offline")}
	start := startSignIn(t, svc, u, "chatgpt", "", nil)
	_, err := completeSignIn(svc, u, start.FlowId, fake.Approve(t, start.AuthorizeUrl))
	assertCode(t, err, connect.CodeFailedPrecondition)
	rows, _ := q.ListUserModelProvidersByUser(context.Background(), u.ID)
	if len(rows) != 0 {
		t.Errorf("created %d providers with a config that could not be sealed", len(rows))
	}
}

// One account can be connected ten times over (plain, with its email, then
// numbered 2 to 9). The eleventh has no label left: it fails, and the refresh
// token it was just issued is revoked rather than orphaned.
func TestSignIn_RunningOutOfLabelsRevokesTheUnusedSignIn(t *testing.T) {
	svc, q, fake := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	var labels []string
	kept := map[string]bool{}
	for range 10 {
		p := chatGPTSignIn(t, svc, fake, u)
		labels = append(labels, p.Label)
		o, _ := storedOAuth(t, q, p.Id)
		kept[o.RefreshToken] = true
	}
	want := []string{
		"ChatGPT", "ChatGPT (pat@example.com)",
		"ChatGPT 2", "ChatGPT 3", "ChatGPT 4", "ChatGPT 5", "ChatGPT 6", "ChatGPT 7", "ChatGPT 8", "ChatGPT 9",
	}
	if strings.Join(labels, "|") != strings.Join(want, "|") {
		t.Fatalf("labels = %v\nwant %v", labels, want)
	}
	if len(fake.Revoked) != 0 {
		t.Fatalf("revoked %v while there were still labels", fake.Revoked)
	}

	start := startSignIn(t, svc, u, "chatgpt", "", nil)
	_, err := completeSignIn(svc, u, start.FlowId, fake.Approve(t, start.AuthorizeUrl))
	assertCode(t, err, connect.CodeFailedPrecondition)
	if len(fake.Revoked) != 1 || fake.Revoked[0] == "" || kept[fake.Revoked[0]] {
		t.Errorf("revoked = %v, want exactly the eleventh sign-in's token", fake.Revoked)
	}
	rows, _ := q.ListUserModelProvidersByUser(context.Background(), u.ID)
	got := make([]string, 0, len(rows))
	for _, r := range rows {
		got = append(got, r.Label)
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("stored labels = %v", got)
	}
}

// A failure that isn't a label clash won't be fixed by another label, so the
// first one ends the attempt.
func TestSignIn_AStoreFailureRevokesTheUnusedSignIn(t *testing.T) {
	svc, q, fake, pool := newSignInServiceWithPool(t)
	u := mustUser(t, q, "pat", false)
	// The error names the label being inserted, which shows how many were tried.
	for _, stmt := range []string{
		`CREATE FUNCTION refuse_insert() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'disk full <%>', NEW.label; END $$`,
		`CREATE TRIGGER refuse_insert BEFORE INSERT ON user_model_providers FOR EACH ROW EXECUTE FUNCTION refuse_insert()`,
	} {
		if _, err := pool.Exec(context.Background(), stmt); err != nil {
			t.Fatal(err)
		}
	}

	start := startSignIn(t, svc, u, "chatgpt", "", nil)
	_, err := completeSignIn(svc, u, start.FlowId, fake.Approve(t, start.AuthorizeUrl))
	assertCode(t, err, connect.CodeFailedPrecondition)
	if !strings.Contains(err.Error(), "disk full <ChatGPT>") {
		t.Errorf("err = %v, want the failure from the first label and no retry under another", err)
	}
	if len(fake.Revoked) != 1 {
		t.Errorf("revoked = %v, want the unused sign-in's token", fake.Revoked)
	}
}

func TestSignIn_DeletingAnOrdinaryProviderRevokesNothing(t *testing.T) {
	svc, q, fake := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	prov := makeProvider(t, q, u.ID, "fake", "main", []byte(`{"api_key":"sk-1"}`))
	if _, err := svc.DeleteUserModelProvider(ctxAs(u), connect.NewRequest(&psmithv1.DeleteUserModelProviderRequest{Id: prov.ID.String()})); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := q.GetUserModelProvider(context.Background(), prov.ID); err == nil {
		t.Error("the row is still there")
	}
	if len(fake.Revoked) != 0 {
		t.Errorf("revoked = %v", fake.Revoked)
	}
}

// A signed-in provider whose config can no longer be read can't be revoked,
// and must still be deletable: it is otherwise stuck in the list forever.
func TestSignIn_DeletingWorksWhenTheConfigCannotBeRead(t *testing.T) {
	svc, q, fake := newSignInService(t)
	u := mustUser(t, q, "pat", false)
	p := chatGPTSignIn(t, svc, fake, u)
	svc.cipher = brokenCipher{decryptErr: errors.New("wrong master key")}
	if _, err := svc.DeleteUserModelProvider(ctxAs(u), connect.NewRequest(&psmithv1.DeleteUserModelProviderRequest{Id: p.Id})); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := q.GetUserModelProvider(context.Background(), uuid.MustParse(p.Id)); err == nil {
		t.Error("the row is still there")
	}
	if len(fake.Revoked) != 0 {
		t.Errorf("revoked = %v, want nothing: the token could not be read", fake.Revoked)
	}
}
