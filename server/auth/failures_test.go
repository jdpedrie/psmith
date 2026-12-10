package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/testutil"
)

func newTestSvcWithPool(t *testing.T) (*Service, *store.Queries, *pgxpool.Pool) {
	t.Helper()
	pool := testutil.Pool(t)
	q := store.New(pool)
	return NewService(q), q, pool
}

// refuse makes every statement of the given kind on a table fail, in this
// test's own database. Statement-level, so it fires even when no row matches.
func refuse(t *testing.T, pool *pgxpool.Pool, op, table string) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `CREATE OR REPLACE FUNCTION refuse_write() RETURNS trigger AS $$
		BEGIN RAISE EXCEPTION 'refused by test'; END $$ LANGUAGE plpgsql`); err != nil {
		t.Fatalf("create function: %v", err)
	}
	name := "refuse_" + strings.ToLower(op) + "_" + table
	if _, err := pool.Exec(ctx, `CREATE TRIGGER `+name+` BEFORE `+op+` ON `+table+` FOR EACH STATEMENT EXECUTE FUNCTION refuse_write()`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
}

func cancelled(ctx context.Context) context.Context {
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	return ctx
}

func reloadUser(t *testing.T, q *store.Queries, id uuid.UUID) store.User {
	t.Helper()
	u, err := q.GetUserByID(context.Background(), id)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	return u
}

// --- Login ---

func TestService_Login_PostLoginHook(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	user := mustCreateUser(t, q, "alice", "alicepass", false)
	login := func() (*connect.Response[psmithv1.LoginResponse], error) {
		return svc.Login(context.Background(), connect.NewRequest(&psmithv1.LoginRequest{Username: "alice", Password: "alicepass"}))
	}

	var seen []uuid.UUID
	svc.SetPostLoginHook(func(_ context.Context, id uuid.UUID) error {
		seen = append(seen, id)
		return nil
	})
	if _, err := login(); err != nil {
		t.Fatalf("Login: %v", err)
	}
	if len(seen) != 1 || seen[0] != user.ID {
		t.Fatalf("hook saw %v, want one call for %s", seen, user.ID)
	}

	// A failed login never reaches the hook.
	_, err := svc.Login(context.Background(), connect.NewRequest(&psmithv1.LoginRequest{Username: "alice", Password: "wrong"}))
	assertCode(t, err, connect.CodeUnauthenticated)
	if len(seen) != 1 {
		t.Errorf("hook ran for a refused login")
	}

	// A hook failure must not lock the user out.
	svc.SetPostLoginHook(func(context.Context, uuid.UUID) error { return errors.New("seeding broke") })
	resp, err := login()
	if err != nil {
		t.Fatalf("Login with a failing hook: %v", err)
	}
	if _, err := q.GetSessionWithUser(context.Background(), hashToken(resp.Msg.SessionToken)); err != nil {
		t.Errorf("session from the login whose hook failed is unusable: %v", err)
	}

	svc.SetPostLoginHook(nil)
	if _, err := login(); err != nil {
		t.Fatalf("Login with the hook cleared: %v", err)
	}
	if len(seen) != 1 {
		t.Errorf("cleared hook still ran")
	}
}

func TestService_Login_StoreFailures(t *testing.T) {
	t.Parallel()
	svc, q, pool := newTestSvcWithPool(t)
	mustCreateUser(t, q, "alice", "alicepass", false)
	req := func() *connect.Request[psmithv1.LoginRequest] {
		return connect.NewRequest(&psmithv1.LoginRequest{Username: "alice", Password: "alicepass"})
	}

	// A lookup failure is not "wrong password".
	_, err := svc.Login(cancelled(context.Background()), req())
	assertCode(t, err, connect.CodeInternal)

	refuse(t, pool, "INSERT", "sessions")
	hookRan := false
	svc.SetPostLoginHook(func(context.Context, uuid.UUID) error { hookRan = true; return nil })
	resp, err := svc.Login(context.Background(), req())
	assertCode(t, err, connect.CodeInternal)
	if resp != nil {
		t.Errorf("a token was returned for a session that was never stored")
	}
	if hookRan {
		t.Error("post-login hook ran though no session was created")
	}
}

func TestService_Logout_HeaderAndStoreFailure(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	token := loginAndGetToken(t, q, "alice", "alicepass")

	short := connect.NewRequest(&psmithv1.LogoutRequest{})
	short.Header().Set("Authorization", "Bear")
	_, err := svc.Logout(context.Background(), short)
	assertCode(t, err, connect.CodeUnauthenticated)

	req := connect.NewRequest(&psmithv1.LogoutRequest{})
	req.Header().Set("Authorization", "Bearer "+token)
	_, err = svc.Logout(cancelled(context.Background()), req)
	assertCode(t, err, connect.CodeInternal)
	if _, err := q.GetSessionWithUser(context.Background(), hashToken(token)); err != nil {
		t.Errorf("session gone after a failed logout: %v", err)
	}
}

// --- ChangePassword ---

func TestService_ChangePassword_Failures(t *testing.T) {
	t.Parallel()
	svc, q, pool := newTestSvcWithPool(t)
	user := mustCreateUser(t, q, "alice", "oldpass", false)
	req := func(newPw string) *connect.Request[psmithv1.ChangePasswordRequest] {
		return connect.NewRequest(&psmithv1.ChangePasswordRequest{OldPassword: "oldpass", NewPassword: newPw})
	}
	stillOld := func(when string) {
		t.Helper()
		if bcrypt.CompareHashAndPassword([]byte(reloadUser(t, q, user.ID).PasswordHash), []byte("oldpass")) != nil {
			t.Errorf("%s: the stored password changed", when)
		}
	}

	_, err := svc.ChangePassword(cancelled(ctxAs(user)), req("newpass"))
	assertCode(t, err, connect.CodeInternal)
	stillOld("lookup failure")

	// bcrypt refuses passwords longer than 72 bytes.
	if _, err := svc.ChangePassword(ctxAs(user), req(strings.Repeat("p", 73))); err == nil {
		t.Error("a 73-byte password was accepted")
	}
	stillOld("unhashable password")

	refuse(t, pool, "UPDATE", "users")
	_, err = svc.ChangePassword(ctxAs(user), req("newpass"))
	assertCode(t, err, connect.CodeInternal)
	stillOld("refused write")

	// A caller whose account was deleted mid-session has no password to check.
	ghost := store.User{ID: uuid.New(), Username: "ghost"}
	if _, err := svc.ChangePassword(ctxAs(ghost), req("newpass")); err == nil {
		t.Error("password changed for an account that does not exist")
	}
}

// --- Admin RPCs ---

func TestService_CreateUser_Failures(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	admin := mustCreateUser(t, q, "root", "rootpass", true)
	mustCreateUser(t, q, "taken", "pw", false)
	count := func() int64 {
		t.Helper()
		n, err := q.CountUsers(context.Background())
		if err != nil {
			t.Fatalf("CountUsers: %v", err)
		}
		return n
	}

	if _, err := svc.CreateUser(ctxAs(admin), connect.NewRequest(&psmithv1.CreateUserRequest{Username: "taken", Password: "pw"})); err == nil {
		t.Error("a second user was created under a taken username")
	}
	if _, err := svc.CreateUser(ctxAs(admin), connect.NewRequest(&psmithv1.CreateUserRequest{Username: "long", Password: strings.Repeat("p", 73)})); err == nil {
		t.Error("a 73-byte password was accepted")
	}
	if n := count(); n != 2 {
		t.Errorf("%d users after two refused creates, want 2", n)
	}
}

func TestService_AdminReads_StoreFailureIsInternal(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	admin := mustCreateUser(t, q, "root", "rootpass", true)
	ctx := cancelled(ctxAs(admin))

	_, err := svc.ListUsers(ctx, connect.NewRequest(&psmithv1.ListUsersRequest{}))
	assertCode(t, err, connect.CodeInternal)
	// Not NotFound: the user exists, the lookup is what failed.
	_, err = svc.GetUser(ctx, connect.NewRequest(&psmithv1.GetUserRequest{Id: admin.ID.String()}))
	assertCode(t, err, connect.CodeInternal)
}

func TestService_UpdateUser_Failures(t *testing.T) {
	t.Parallel()
	svc, q, pool := newTestSvcWithPool(t)
	admin := mustCreateUser(t, q, "root", "rootpass", true)
	target := mustCreateUser(t, q, "bob", "bobpass", false)
	name := "Bob"
	if err := q.UpdateUserDisplayName(context.Background(), store.UpdateUserDisplayNameParams{ID: target.ID, DisplayName: &name}); err != nil {
		t.Fatalf("seed display name: %v", err)
	}

	// With no fields to change the only statement is the final read.
	_, err := svc.UpdateUser(cancelled(ctxAs(admin)), connect.NewRequest(&psmithv1.UpdateUserRequest{Id: target.ID.String()}))
	assertCode(t, err, connect.CodeInternal)

	refuse(t, pool, "UPDATE", "users")
	newName, yes := "Robert", true
	for label, msg := range map[string]*psmithv1.UpdateUserRequest{
		"clear display name": {Id: target.ID.String(), ClearFields: []string{"display_name"}},
		"set display name":   {Id: target.ID.String(), DisplayName: &newName},
		"promote":            {Id: target.ID.String(), IsAdmin: &yes},
	} {
		_, err := svc.UpdateUser(ctxAs(admin), connect.NewRequest(msg))
		if err == nil {
			t.Errorf("%s: succeeded though the write was refused", label)
			continue
		}
		assertCode(t, err, connect.CodeInternal)
	}
	got := reloadUser(t, q, target.ID)
	if got.DisplayName == nil || *got.DisplayName != "Bob" || got.IsAdmin {
		t.Errorf("user after refused updates = %+v", got)
	}
}

func TestService_UpdateUser_NoFieldsReturnsTheUserUnchanged(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	admin := mustCreateUser(t, q, "root", "rootpass", true)
	target := mustCreateUser(t, q, "bob", "bobpass", false)

	resp, err := svc.UpdateUser(ctxAs(admin), connect.NewRequest(&psmithv1.UpdateUserRequest{
		Id: target.ID.String(), ClearFields: []string{"not_a_field"},
	}))
	if err != nil {
		t.Fatalf("UpdateUser: %v", err)
	}
	if resp.Msg.User.Id != target.ID.String() || resp.Msg.User.Username != "bob" || resp.Msg.User.IsAdmin || resp.Msg.User.DisplayName != nil {
		t.Errorf("user = %+v", resp.Msg.User)
	}

	if _, err := svc.UpdateUser(ctxAs(admin), connect.NewRequest(&psmithv1.UpdateUserRequest{Id: uuid.NewString()})); err == nil {
		t.Error("updating a user that does not exist succeeded")
	}
}

func TestService_DeleteUser_Failures(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	admin := mustCreateUser(t, q, "root", "rootpass", true)
	target := mustCreateUser(t, q, "bob", "bobpass", false)

	_, err := svc.DeleteUser(ctxAs(admin), connect.NewRequest(&psmithv1.DeleteUserRequest{Id: "nope"}))
	assertCode(t, err, connect.CodeInvalidArgument)
	_, err = svc.DeleteUser(cancelled(ctxAs(admin)), connect.NewRequest(&psmithv1.DeleteUserRequest{Id: target.ID.String()}))
	assertCode(t, err, connect.CodeInternal)
	if got := reloadUser(t, q, target.ID); got.Username != "bob" {
		t.Errorf("user after a failed delete = %+v", got)
	}
}

func TestService_AdminResetPassword_Failures(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	admin := mustCreateUser(t, q, "root", "rootpass", true)
	target := mustCreateUser(t, q, "bob", "bobpass", false)
	req := func(pw string) *connect.Request[psmithv1.AdminResetPasswordRequest] {
		return connect.NewRequest(&psmithv1.AdminResetPasswordRequest{UserId: target.ID.String(), NewPassword: pw})
	}

	if _, err := svc.AdminResetPassword(ctxAs(admin), req(strings.Repeat("p", 73))); err == nil {
		t.Error("a 73-byte password was accepted")
	}
	_, err := svc.AdminResetPassword(cancelled(ctxAs(admin)), req("fresh"))
	assertCode(t, err, connect.CodeInternal)
	if bcrypt.CompareHashAndPassword([]byte(reloadUser(t, q, target.ID).PasswordHash), []byte("bobpass")) != nil {
		t.Error("password changed by a reset that reported failure")
	}
}

func TestBuildVersion_MatchesProbe(t *testing.T) {
	// Not parallel: stamps the package-level build version.
	prev := buildVersion
	buildVersion = "abc1234+202601010000"
	t.Cleanup(func() { buildVersion = prev })

	if got := BuildVersion(); got != "abc1234+202601010000" {
		t.Errorf("BuildVersion() = %q", got)
	}
	resp, err := NewService(nil).Probe(context.Background(), connect.NewRequest(&psmithv1.ProbeRequest{}))
	if err != nil || resp.Msg.Version != BuildVersion() || resp.Msg.Server != "psmithd" {
		t.Errorf("Probe = %+v, %v", resp.Msg, err)
	}
}

// --- Bootstrap ---

func TestBootstrap_Failures(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)

	err := Bootstrap(cancelled(context.Background()), q, "admin", "pw")
	if err == nil || !strings.Contains(err.Error(), "count users") {
		t.Errorf("count failure: err = %v", err)
	}
	err = Bootstrap(context.Background(), q, "admin", strings.Repeat("p", 73))
	if err == nil || !strings.Contains(err.Error(), "hash bootstrap password") {
		t.Errorf("unhashable password: err = %v", err)
	}
	refuse(t, pool, "INSERT", "users")
	err = Bootstrap(context.Background(), q, "admin", "pw")
	if err == nil || !strings.Contains(err.Error(), "create admin user") {
		t.Errorf("refused insert: err = %v", err)
	}
	if n, _ := q.CountUsers(context.Background()); n != 0 {
		t.Errorf("%d users after three failed bootstraps", n)
	}
}

// --- Client id ---

func TestClientID_ContextRoundTrip(t *testing.T) {
	t.Parallel()
	base := context.Background()
	if got := ClientIDFrom(base); got != "" {
		t.Errorf("ClientIDFrom(empty) = %q", got)
	}
	if ctx := ContextWithClientID(base, ""); ctx != base {
		t.Error("an empty client id produced a new context")
	}
	ctx := ContextWithClientID(base, "mac-1")
	if got := ClientIDFrom(ctx); got != "mac-1" {
		t.Errorf("ClientIDFrom = %q, want mac-1", got)
	}
	if got := ClientIDFrom(base); got != "" {
		t.Errorf("parent context picked up the id: %q", got)
	}
}

// --- Interceptor ---

func TestInterceptor_AttachesClientID(t *testing.T) {
	t.Parallel()
	capture, q, client := newInterceptedServer(t)
	token := loginAndGetToken(t, q, "alice", "alicepass")

	req := connect.NewRequest(&psmithv1.WhoAmIRequest{})
	req.Header().Set("Authorization", "Bearer "+token)
	req.Header().Set(ClientIDHeader, "ios-7")
	if _, err := client.WhoAmI(context.Background(), req); err != nil {
		t.Fatalf("WhoAmI: %v", err)
	}
	if got := ClientIDFrom(capture.got); got != "ios-7" {
		t.Errorf("handler saw client id %q, want ios-7", got)
	}

	req = connect.NewRequest(&psmithv1.WhoAmIRequest{})
	req.Header().Set("Authorization", "Bearer "+token)
	if _, err := client.WhoAmI(context.Background(), req); err != nil {
		t.Fatalf("WhoAmI without a client id: %v", err)
	}
	if got := ClientIDFrom(capture.got); got != "" {
		t.Errorf("handler saw client id %q from a request that sent none", got)
	}
}

func TestInterceptor_StoreFailureIsInternalNotUnauthenticated(t *testing.T) {
	t.Parallel()
	_, q, _ := newInterceptedServer(t)
	token := loginAndGetToken(t, q, "alice", "alicepass")
	i := NewInterceptor(q)

	called := false
	next := func(context.Context, connect.AnyRequest) (connect.AnyResponse, error) {
		called = true
		return nil, nil
	}
	req := connect.NewRequest(&psmithv1.WhoAmIRequest{})
	req.Header().Set("Authorization", "Bearer "+token)
	_, err := i.WrapUnary(next)(cancelled(context.Background()), req)
	assertCode(t, err, connect.CodeInternal)
	if errors.Is(err, ErrUnauthenticated) {
		t.Error("a database failure was reported as a bad session; clients would sign the user out")
	}
	if called {
		t.Error("handler ran without an authenticated user")
	}
}

// A failed last-seen write must not turn a valid session away.
func TestAuthenticateBearer_TouchFailureIsNotFatal(t *testing.T) {
	t.Parallel()
	_, q, _, pool := newInterceptedServerWithPool(t)
	token := loginAndGetToken(t, q, "alice", "alicepass")
	refuse(t, pool, "UPDATE", "sessions")

	u, err := AuthenticateBearer(context.Background(), q, "Bearer "+token)
	if err != nil {
		t.Fatalf("AuthenticateBearer: %v", err)
	}
	if u.Username != "alice" {
		t.Errorf("user = %+v", u)
	}
}

func TestAuthenticateBearer_HeaderShapes(t *testing.T) {
	t.Parallel()
	_, q, _ := newInterceptedServer(t)
	token := loginAndGetToken(t, q, "alice", "alicepass")
	for _, header := range []string{"", token, "bearer " + token, "Basic " + token, "Bearer ", "Bearer " + token + "x"} {
		if _, err := AuthenticateBearer(context.Background(), q, header); !errors.Is(err, ErrUnauthenticated) {
			t.Errorf("header %q: err = %v, want ErrUnauthenticated", header, err)
		}
	}
}

// fakeStreamConn is the part of a streaming connection the interceptor reads.
type fakeStreamConn struct {
	connect.StreamingHandlerConn
	procedure string
	header    http.Header
}

func (c *fakeStreamConn) Spec() connect.Spec         { return connect.Spec{Procedure: c.procedure} }
func (c *fakeStreamConn) RequestHeader() http.Header { return c.header }

func TestInterceptor_StreamingHandler(t *testing.T) {
	t.Parallel()
	_, q, _ := newInterceptedServer(t)
	token := loginAndGetToken(t, q, "alice", "alicepass")
	const open = "/psmith.v1.Open/Stream"
	i := NewInterceptor(q, open)

	var got context.Context
	calls := 0
	handlerErr := errors.New("from the handler")
	next := func(ctx context.Context, _ connect.StreamingHandlerConn) error {
		got = ctx
		calls++
		return handlerErr
	}
	wrapped := i.WrapStreamingHandler(next)

	err := wrapped(context.Background(), &fakeStreamConn{procedure: "/psmith.v1.Closed/Stream", header: http.Header{}})
	assertCode(t, err, connect.CodeUnauthenticated)
	if calls != 0 {
		t.Fatal("stream handler ran without a session")
	}

	h := http.Header{}
	h.Set("Authorization", "Bearer "+token)
	h.Set(ClientIDHeader, "web-3")
	err = wrapped(context.Background(), &fakeStreamConn{procedure: "/psmith.v1.Closed/Stream", header: h})
	if !errors.Is(err, handlerErr) || calls != 1 {
		t.Fatalf("err = %v, calls = %d; want the handler's own error after one call", err, calls)
	}
	if u, ok := FromContext(got); !ok || u.Username != "alice" {
		t.Errorf("stream handler saw user %+v, %v", u, ok)
	}
	if id := ClientIDFrom(got); id != "web-3" {
		t.Errorf("stream handler saw client id %q", id)
	}

	// A procedure on the unauthenticated list runs with no session and no user.
	err = wrapped(context.Background(), &fakeStreamConn{procedure: open, header: http.Header{}})
	if !errors.Is(err, handlerErr) || calls != 2 {
		t.Fatalf("open procedure: err = %v, calls = %d", err, calls)
	}
	if _, ok := FromContext(got); ok {
		t.Error("an unauthenticated procedure was handed a user")
	}
}

func TestInterceptor_StreamingClientIsPassedThrough(t *testing.T) {
	t.Parallel()
	i := NewInterceptor(nil)
	calls := 0
	next := func(context.Context, connect.Spec) connect.StreamingClientConn {
		calls++
		return nil
	}
	i.WrapStreamingClient(next)(context.Background(), connect.Spec{})
	if calls != 1 {
		t.Errorf("underlying client func called %d times, want 1", calls)
	}
}

func TestExportedContextWithUser_IsReadByFromContext(t *testing.T) {
	t.Parallel()
	want := User{ID: uuid.New(), Username: "carol", IsAdmin: true}
	got, ok := FromContext(ContextWithUser(context.Background(), want))
	if !ok || got != want {
		t.Errorf("FromContext = %+v, %v; want %+v", got, ok, want)
	}
}
