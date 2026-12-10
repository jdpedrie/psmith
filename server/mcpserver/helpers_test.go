package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/elicit"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/store"

	// brave_search carries a global secret field, select options and
	// defaults; text_injector is a plain all-optional config. Neither is
	// linked into this package's test binary otherwise.
	_ "github.com/jdpedrie/psmith/plugins/brave_search"
	_ "github.com/jdpedrie/psmith/plugins/text_injector"
)

// addUser creates a second account in the fixture's database and returns a
// context authenticated as it.
func addUser(t *testing.T, f *fixture, username string) (store.User, context.Context) {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid: %v", err)
	}
	u, err := f.queries.CreateUser(f.ctx, store.CreateUserParams{
		ID:           id,
		Username:     username,
		PasswordHash: "x",
	})
	if err != nil {
		t.Fatalf("CreateUser(%s): %v", username, err)
	}
	return u, auth.ContextWithUser(context.Background(), auth.User{
		ID:          u.ID,
		Username:    u.Username,
		DisplayName: u.DisplayName,
		IsAdmin:     u.IsAdmin,
		CreatedAt:   u.CreatedAt,
		UpdatedAt:   u.UpdatedAt,
	})
}

func resultText(t *testing.T, tr ToolResult) string {
	t.Helper()
	if len(tr.Content) != 1 || tr.Content[0].Type != "text" {
		t.Fatalf("expected exactly one text content item, got %+v", tr.Content)
	}
	return tr.Content[0].Text
}

// wantToolError asserts an in-band tool failure whose message contains want.
func wantToolError(t *testing.T, tr ToolResult, want string) {
	t.Helper()
	if !tr.IsError {
		t.Fatalf("expected isError containing %q, got success: %s", want, resultText(t, tr))
	}
	if got := resultText(t, tr); !strings.Contains(got, want) {
		t.Fatalf("error text = %q, want it to contain %q", got, want)
	}
}

// decodeOK asserts success and decodes the JSON payload into a generic map.
func decodeOK(t *testing.T, tr ToolResult) map[string]any {
	t.Helper()
	if tr.IsError {
		t.Fatalf("unexpected tool error: %s", resultText(t, tr))
	}
	var out map[string]any
	mustDecodeText(t, tr, &out)
	return out
}

func objects(t *testing.T, v any) []map[string]any {
	t.Helper()
	list, ok := v.([]any)
	if !ok {
		t.Fatalf("expected a JSON array, got %T (%v)", v, v)
	}
	out := make([]map[string]any, 0, len(list))
	for _, e := range list {
		m, ok := e.(map[string]any)
		if !ok {
			t.Fatalf("expected array of objects, got element %T", e)
		}
		out = append(out, m)
	}
	return out
}

// createProfile makes a profile through the tool and returns its id.
func createProfile(t *testing.T, f *fixture, ctx context.Context, args map[string]any) string {
	t.Helper()
	body := decodeOK(t, callTool(t, f.server, ctx, "create_profile", args))
	id, _ := body["profile"].(map[string]any)["id"].(string)
	if id == "" {
		t.Fatalf("create_profile returned no id: %v", body)
	}
	return id
}

func getProfileProto(t *testing.T, f *fixture, ctx context.Context, id string) *psmithv1.Profile {
	t.Helper()
	resp, err := f.server.profilesSvc.GetProfile(ctx, connect.NewRequest(&psmithv1.GetProfileRequest{Id: id}))
	if err != nil {
		t.Fatalf("GetProfile(%s): %v", id, err)
	}
	return resp.Msg.GetProfile()
}

// --- elicitation -------------------------------------------------------------

type elicitStep struct {
	resp elicit.Response
	err  error
}

// scriptedElicit answers each Elicit call with the next scripted step and
// records what was asked.
type scriptedElicit struct {
	mu    sync.Mutex
	steps []elicitStep
	seen  []elicit.Request
}

func (s *scriptedElicit) Elicit(_ context.Context, req elicit.Request) (elicit.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, req)
	if len(s.steps) == 0 {
		return elicit.Response{}, errors.New("scriptedElicit: unexpected call")
	}
	step := s.steps[0]
	s.steps = s.steps[1:]
	return step.resp, step.err
}

func accept(content string) elicitStep {
	return elicitStep{resp: elicit.Response{Action: elicit.ActionAccept, Content: json.RawMessage(content)}}
}

func withElicit(ctx context.Context, steps ...elicitStep) (context.Context, *scriptedElicit) {
	ec := &scriptedElicit{steps: steps}
	return elicit.WithClient(ctx, ec), ec
}

// --- fake provider driver ----------------------------------------------------

type fakeDriver struct {
	typeName string
	models   []providers.Model
	discErr  error
}

func (d *fakeDriver) Type() string                                  { return d.typeName }
func (d *fakeDriver) Stateful() bool                                { return false }
func (d *fakeDriver) RenderThinkingToText(_ json.RawMessage) string { return "" }
func (d *fakeDriver) DiscoverModels(_ context.Context) ([]providers.Model, error) {
	if d.discErr != nil {
		return nil, d.discErr
	}
	return d.models, nil
}

// registerFakeDriver registers a provider type unique to the calling test.
// The registry is process-global and has no unregister.
func registerFakeDriver(t *testing.T, models []providers.Model, discErr error) string {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid: %v", err)
	}
	typeName := fmt.Sprintf("mcpserver-fake-%s", id)
	providers.Register(typeName, func(_ providers.Deps, _ json.RawMessage) (providers.Provider, error) {
		return &fakeDriver{typeName: typeName, models: models, discErr: discErr}, nil
	})
	return typeName
}

func makeProvider(t *testing.T, f *fixture, userID uuid.UUID, typeName, label string) store.UserModelProvider {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid: %v", err)
	}
	row, err := f.queries.CreateUserModelProvider(f.ctx, store.CreateUserModelProviderParams{
		ID:              id,
		UserID:          userID,
		Type:            typeName,
		Label:           label,
		ConfigEncrypted: []byte(`{"api_key":"sk-stored-secret"}`),
	})
	if err != nil {
		t.Fatalf("CreateUserModelProvider: %v", err)
	}
	return row
}

var fakeModels = []providers.Model{
	{
		ID:              "alpha-1",
		DisplayName:     "Alpha One",
		ContextWindow:   200_000,
		MaxOutputTokens: 8_192,
		Capabilities:    providers.ModelCapabilities{Streaming: true, ToolUse: true, Vision: true},
	},
	{ID: "beta-2", DisplayName: "Beta Two"},
}
