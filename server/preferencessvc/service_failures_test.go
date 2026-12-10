package preferencessvc

import (
	"context"
	"errors"
	"testing"

	"connectrpc.com/connect"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/testutil"
)

func wantCode(t *testing.T, err error, want connect.Code) {
	t.Helper()
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != want {
		t.Fatalf("err = %v, want code %v", err, want)
	}
}

// A failed read must not be mistaken for "no row yet": answering with the
// defaults would let the next update overwrite the user's stored settings.
func TestPreferences_ReadFailureIsInternalNotDefaults(t *testing.T) {
	t.Parallel()
	q := store.New(testutil.Pool(t))
	svc := NewService(q)
	user := mustUser(t, q)
	ctx, cancel := context.WithCancel(ctxAsUser(user))
	cancel()

	get, err := svc.GetPreferences(ctx, connect.NewRequest(&psmithv1.GetPreferencesRequest{}))
	wantCode(t, err, connect.CodeInternal)
	if get != nil {
		t.Errorf("GetPreferences answered %+v alongside the error", get.Msg)
	}
	tokens := int32(5000)
	_, err = svc.UpdatePreferences(ctx, connect.NewRequest(&psmithv1.UpdatePreferencesRequest{ContextWarningTokens: &tokens}))
	wantCode(t, err, connect.CodeInternal)
}

func TestUpdate_WriteFailureIsInternalAndKeepsTheStoredRow(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	svc := NewService(q)
	user := mustUser(t, q)
	bg := context.Background()

	before := int32(1000)
	if _, err := svc.UpdatePreferences(ctxAsUser(user), connect.NewRequest(&psmithv1.UpdatePreferencesRequest{ContextWarningTokens: &before})); err != nil {
		t.Fatalf("seed UpdatePreferences: %v", err)
	}
	if _, err := pool.Exec(bg, `CREATE FUNCTION refuse_write() RETURNS trigger AS $$
		BEGIN RAISE EXCEPTION 'refused by test'; END $$ LANGUAGE plpgsql`); err != nil {
		t.Fatalf("create function: %v", err)
	}
	if _, err := pool.Exec(bg, `CREATE TRIGGER refuse BEFORE INSERT OR UPDATE ON user_preferences
		FOR EACH STATEMENT EXECUTE FUNCTION refuse_write()`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	after := int32(9000)
	_, err := svc.UpdatePreferences(ctxAsUser(user), connect.NewRequest(&psmithv1.UpdatePreferencesRequest{ContextWarningTokens: &after}))
	wantCode(t, err, connect.CodeInternal)

	resp, err := svc.GetPreferences(ctxAsUser(user), connect.NewRequest(&psmithv1.GetPreferencesRequest{}))
	if err != nil {
		t.Fatalf("GetPreferences: %v", err)
	}
	if got := resp.Msg.Preferences.GetContextWarningTokens(); got != 1000 {
		t.Errorf("context_warning_tokens = %d after a refused write, want 1000", got)
	}
}
