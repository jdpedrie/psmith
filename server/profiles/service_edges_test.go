package profiles

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/events"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/testutil"
)

func modePtr(m psmithv1.CompressionMode) *psmithv1.CompressionMode { return &m }

func mustGetProfile(t *testing.T, q *store.Queries, id uuid.UUID) store.Profile {
	t.Helper()
	p, err := q.GetProfileByID(context.Background(), id)
	if err != nil {
		t.Fatalf("GetProfileByID: %v", err)
	}
	return p
}

// corruptDefaults writes a default_settings blob that is valid JSONB but not
// the shape the service stores, which is what a hand-edited or half-migrated
// row looks like.
func corruptDefaults(t *testing.T, q *store.Queries, id uuid.UUID) {
	t.Helper()
	if err := q.UpdateProfileDefaultSettings(context.Background(), store.UpdateProfileDefaultSettingsParams{
		ID:              id,
		DefaultSettings: []byte(`{"call_settings":{"temperature":"hot"}}`),
	}); err != nil {
		t.Fatalf("corrupt default_settings: %v", err)
	}
}

// --- construction and events -----------------------------------------------

func TestNewService_NilCipherStoresPlaintext(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	svc := NewService(q, pool, nil)
	u := mustCreateUser(t, q, "nil-cipher")
	p := mustProfile(t, q, u.ID, "p", nil)

	cfg := []byte(`{"system_prefix":"hello"}`)
	if _, err := svc.SetProfilePlugins(ctxAs(u), connect.NewRequest(&psmithv1.SetProfilePluginsRequest{
		ProfileId: p.ID.String(),
		Plugins:   []*psmithv1.ProfilePlugin{{PluginName: "text_injector", Config: cfg}},
	})); err != nil {
		t.Fatalf("SetProfilePlugins with a nil cipher: %v", err)
	}
	rows, err := q.ListProfilePlugins(context.Background(), p.ID)
	if err != nil {
		t.Fatalf("ListProfilePlugins: %v", err)
	}
	if len(rows) != 1 || string(rows[0].ConfigEncrypted) != string(cfg) {
		t.Errorf("a nil cipher should behave as crypto.Nop; stored %q", rows[0].ConfigEncrypted)
	}
}

func TestService_PublishesProfileEvents(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	bus := events.New(nil)
	if got := svc.WithBus(bus); got != svc {
		t.Fatal("WithBus should return the receiver")
	}
	alice := mustCreateUser(t, q, "alice")
	bob := mustCreateUser(t, q, "bob")

	aliceEvents, stopAlice := bus.Subscribe(alice.ID)
	defer stopAlice()
	bobEvents, stopBob := bus.Subscribe(bob.ID)
	defer stopBob()

	ctx := auth.ContextWithClientID(ctxAs(alice), "mac-1")
	created, err := svc.CreateProfile(ctx, connect.NewRequest(&psmithv1.CreateProfileRequest{Name: "p"}))
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	id := created.Msg.Profile.Id
	if _, err := svc.UpdateProfile(ctx, connect.NewRequest(&psmithv1.UpdateProfileRequest{Id: id, Name: strPtr("renamed")})); err != nil {
		t.Fatalf("UpdateProfile: %v", err)
	}
	if _, err := svc.DeleteProfile(ctx, connect.NewRequest(&psmithv1.DeleteProfileRequest{Id: id})); err != nil {
		t.Fatalf("DeleteProfile: %v", err)
	}

	want := []events.ProfileChangeKind{events.ProfileChangeCreated, events.ProfileChangeUpdated, events.ProfileChangeDeleted}
	for _, kind := range want {
		select {
		case ev := <-aliceEvents:
			if ev.Type != events.ProfileChanged || ev.UserID != alice.ID {
				t.Errorf("event addressed wrong: %+v", ev)
			}
			if ev.Profile.Kind != kind || ev.Profile.ProfileID.String() != id {
				t.Errorf("payload = %+v, want kind %v for profile %s", ev.Profile, kind, id)
			}
			if ev.OriginClientID != "mac-1" {
				t.Errorf("origin client id = %q, want mac-1", ev.OriginClientID)
			}
		default:
			t.Fatalf("no event buffered for kind %v", kind)
		}
	}
	select {
	case ev := <-bobEvents:
		t.Errorf("bob received alice's event: %+v", ev)
	default:
	}
}

// --- CreateProfile ---------------------------------------------------------

func TestService_CreateProfile_RejectsBadReferences(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	alice := mustCreateUser(t, q, "alice")
	bob := mustCreateUser(t, q, "bob")
	bobProv := mustCreateProvider(t, q, bob.ID)

	cases := map[string]*psmithv1.CreateProfileRequest{
		"compression provider not a uuid": {Name: "p", CompressionProviderId: strPtr("nope")},
		"compression mode unspecified":    {Name: "p", CompressionMode: modePtr(psmithv1.CompressionMode_COMPRESSION_MODE_UNSPECIFIED)},
		"compression mode out of range":   {Name: "p", CompressionMode: modePtr(psmithv1.CompressionMode(99))},
		"title provider not a uuid":       {Name: "p", TitleProviderId: strPtr("nope")},
		"title provider owned by another": {Name: "p", TitleProviderId: strPtr(bobProv.ID.String())},
		"title provider missing":          {Name: "p", TitleProviderId: strPtr(uuid.NewString())},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := svc.CreateProfile(ctxAs(alice), connect.NewRequest(req))
			assertCode(t, err, connect.CodeInvalidArgument)
		})
	}

	rows, err := q.ListProfilesByUser(context.Background(), alice.ID)
	if err != nil {
		t.Fatalf("ListProfilesByUser: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("rejected creates left %d rows behind", len(rows))
	}
}

func TestService_CreateProfile_TitleProviderStored(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	alice := mustCreateUser(t, q, "alice")
	prov := mustCreateProvider(t, q, alice.ID)

	resp, err := svc.CreateProfile(ctxAs(alice), connect.NewRequest(&psmithv1.CreateProfileRequest{
		Name:            "p",
		TitleProviderId: strPtr(prov.ID.String()),
		TitleModelId:    strPtr("small"),
	}))
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	if got := resp.Msg.Profile.GetTitleProviderId(); got != prov.ID.String() {
		t.Errorf("title_provider_id = %q want %s", got, prov.ID)
	}
	row := mustGetProfile(t, q, uuid.MustParse(resp.Msg.Profile.Id))
	if row.TitleProviderID == nil || *row.TitleProviderID != prov.ID {
		t.Errorf("stored title_provider_id = %v", row.TitleProviderID)
	}
}

// protojson refuses a string that is not UTF-8, which is the one way encoding
// the defaults can fail. Nothing may be written when it does.
func TestService_CreateProfile_UnencodableDefaultsWritesNothing(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	alice := mustCreateUser(t, q, "alice")

	bad := &psmithv1.ProfileDefaults{CallSettings: &psmithv1.CallSettings{StopSequences: []string{"\xff"}}}
	if _, err := defaultsToJSON(bad); err == nil || !strings.Contains(err.Error(), "encode call_settings") {
		t.Fatalf("defaultsToJSON err = %v, want an encode call_settings error", err)
	}

	_, err := svc.CreateProfile(ctxAs(alice), connect.NewRequest(&psmithv1.CreateProfileRequest{Name: "p", DefaultSettings: bad}))
	assertCode(t, err, connect.CodeInternal)

	p := mustProfile(t, q, alice.ID, "existing", nil)
	_, err = svc.UpdateProfile(ctxAs(alice), connect.NewRequest(&psmithv1.UpdateProfileRequest{Id: p.ID.String(), DefaultSettings: bad}))
	assertCode(t, err, connect.CodeInternal)

	rows, err := q.ListProfilesByUser(context.Background(), alice.ID)
	if err != nil {
		t.Fatalf("ListProfilesByUser: %v", err)
	}
	if len(rows) != 1 || rows[0].DefaultSettings != nil {
		t.Errorf("want only the untouched existing row, got %d rows (defaults %q)", len(rows), rows[0].DefaultSettings)
	}
}

func TestService_CreateProfile_DatabaseFaults(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	alice := mustCreateUser(t, q, "alice")
	parent := mustProfile(t, q, alice.ID, "parent", nil)
	prov := mustCreateProvider(t, q, alice.ID)

	cases := []struct {
		query string
		req   *psmithv1.CreateProfileRequest
	}{
		{"GetProfileByID", &psmithv1.CreateProfileRequest{Name: "c", ParentProfileId: strPtr(parent.ID.String())}},
		{"GetUserModelProvider", &psmithv1.CreateProfileRequest{Name: "c", CompressionProviderId: strPtr(prov.ID.String())}},
		{"CreateProfile", &psmithv1.CreateProfileRequest{Name: "c"}},
	}
	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			_, err := faultSvc(pool, tc.query, 0).CreateProfile(ctxAs(alice), connect.NewRequest(tc.req))
			assertCode(t, err, connect.CodeInternal)
			assertInjected(t, err)
		})
	}
}

// --- ListProfiles / GetProfile ---------------------------------------------

func TestService_ListProfiles_PageSizeIsCapped(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	alice := mustCreateUser(t, q, "alice")
	for i := 0; i < MaxProfilePageSize+1; i++ {
		mustProfile(t, q, alice.ID, fmt.Sprintf("p%03d", i), nil)
	}

	resp, err := svc.ListProfiles(ctxAs(alice), connect.NewRequest(&psmithv1.ListProfilesRequest{PageSize: 5000}))
	if err != nil {
		t.Fatalf("ListProfiles: %v", err)
	}
	if len(resp.Msg.Profiles) != MaxProfilePageSize {
		t.Errorf("page holds %d profiles, want the cap of %d", len(resp.Msg.Profiles), MaxProfilePageSize)
	}
	if resp.Msg.NextPageToken == "" {
		t.Error("one profile is left, so a next_page_token is expected")
	}
}

func TestService_ReadsFailOnUndecodableDefaults(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	alice := mustCreateUser(t, q, "alice")
	p := mustProfile(t, q, alice.ID, "p", nil)
	corruptDefaults(t, q, p.ID)
	ctx := ctxAs(alice)

	_, err := svc.GetProfile(ctx, connect.NewRequest(&psmithv1.GetProfileRequest{Id: p.ID.String()}))
	assertCode(t, err, connect.CodeInternal)
	if err == nil || !strings.Contains(err.Error(), "decode call_settings") {
		t.Errorf("GetProfile err = %v, want it to name call_settings", err)
	}

	_, err = svc.ListProfiles(ctx, connect.NewRequest(&psmithv1.ListProfilesRequest{}))
	assertCode(t, err, connect.CodeInternal)

	_, err = svc.UpdateProfile(ctx, connect.NewRequest(&psmithv1.UpdateProfileRequest{Id: p.ID.String(), Name: strPtr("renamed")}))
	assertCode(t, err, connect.CodeInternal)

	_, err = svc.ExportProfile(ctx, connect.NewRequest(&psmithv1.ExportProfileRequest{ProfileId: p.ID.String()}))
	assertCode(t, err, connect.CodeInternal)
	_, err = svc.ExportProfile(ctx, connect.NewRequest(&psmithv1.ExportProfileRequest{ProfileId: p.ID.String(), PreserveChain: true}))
	assertCode(t, err, connect.CodeInternal)

	// A blob that is not an object at all fails one step earlier.
	if _, err := DefaultsFromJSON([]byte(`[1]`)); err == nil || !strings.Contains(err.Error(), "decode default_settings") {
		t.Errorf("DefaultsFromJSON([1]) err = %v", err)
	}
}

// The child itself is readable; only the inherited view is broken, so the
// failure is a precondition on the chain and not an internal error.
func TestService_GetProfile_ResolveFailsOnBrokenParent(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	alice := mustCreateUser(t, q, "alice")
	parent := mustProfile(t, q, alice.ID, "parent", nil)
	child := mustProfile(t, q, alice.ID, "child", &parent.ID)
	corruptDefaults(t, q, parent.ID)

	plain, err := svc.GetProfile(ctxAs(alice), connect.NewRequest(&psmithv1.GetProfileRequest{Id: child.ID.String()}))
	if err != nil {
		t.Fatalf("unresolved GetProfile should still work: %v", err)
	}
	if plain.Msg.Resolved != nil {
		t.Error("resolved should be unset when resolve was not requested")
	}

	_, err = svc.GetProfile(ctxAs(alice), connect.NewRequest(&psmithv1.GetProfileRequest{Id: child.ID.String(), Resolve: true}))
	assertCode(t, err, connect.CodeFailedPrecondition)
}

func TestService_ReadFaults(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	alice := mustCreateUser(t, q, "alice")
	p := mustProfile(t, q, alice.ID, "p", nil)
	ctx := ctxAs(alice)

	t.Run("ListProfilesByUser", func(t *testing.T) {
		_, err := faultSvc(pool, "ListProfilesByUser", 0).ListProfiles(ctx, connect.NewRequest(&psmithv1.ListProfilesRequest{}))
		assertCode(t, err, connect.CodeInternal)
		assertInjected(t, err)
	})
	t.Run("ListProfilesByUserPaged", func(t *testing.T) {
		_, err := faultSvc(pool, "ListProfilesByUserPaged", 0).ListProfiles(ctx, connect.NewRequest(&psmithv1.ListProfilesRequest{PageSize: 2}))
		assertCode(t, err, connect.CodeInternal)
		assertInjected(t, err)
	})
	t.Run("GetProfileByID", func(t *testing.T) {
		_, err := faultSvc(pool, "GetProfileByID", 0).GetProfile(ctx, connect.NewRequest(&psmithv1.GetProfileRequest{Id: p.ID.String()}))
		assertCode(t, err, connect.CodeInternal)
		assertInjected(t, err)
	})
	t.Run("DeleteProfile", func(t *testing.T) {
		_, err := faultSvc(pool, "DeleteProfile", 0).DeleteProfile(ctx, connect.NewRequest(&psmithv1.DeleteProfileRequest{Id: p.ID.String()}))
		assertCode(t, err, connect.CodeInternal)
		assertInjected(t, err)
		mustGetProfile(t, q, p.ID)
	})
	t.Run("ListProfilePlugins", func(t *testing.T) {
		_, err := faultSvc(pool, "ListProfilePlugins", 0).GetProfilePlugins(ctx, connect.NewRequest(&psmithv1.GetProfilePluginsRequest{ProfileId: p.ID.String()}))
		assertCode(t, err, connect.CodeInternal)
		assertInjected(t, err)
	})
	t.Run("ListUserMCPServers in ListPluginTypes", func(t *testing.T) {
		_, err := faultSvc(pool, "ListUserMCPServers", 0).ListPluginTypes(ctx, connect.NewRequest(&psmithv1.ListPluginTypesRequest{}))
		assertCode(t, err, connect.CodeInternal)
		assertInjected(t, err)
	})
}

// --- UpdateProfile ---------------------------------------------------------

func TestService_UpdateProfile_SetThenClearEveryField(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	alice := mustCreateUser(t, q, "alice")
	prov := mustCreateProvider(t, q, alice.ID)
	parent := mustProfile(t, q, alice.ID, "parent", nil)
	p := mustProfile(t, q, alice.ID, "p", nil)
	ctx := ctxAs(alice)

	set, err := svc.UpdateProfile(ctx, connect.NewRequest(&psmithv1.UpdateProfileRequest{
		Id:                    p.ID.String(),
		SystemMessage:         strPtr("sys"),
		DefaultUserMessage:    strPtr("dum"),
		CompressionGuide:      strPtr("guide"),
		WelcomeMessage:        strPtr("welcome"),
		ParentProfileId:       strPtr(parent.ID.String()),
		CompressionMode:       modePtr(psmithv1.CompressionMode_COMPRESSION_MODE_APPEND),
		CompressionProviderId: strPtr(prov.ID.String()),
		CompressionModelId:    strPtr("cm"),
		DefaultSettings:       &psmithv1.ProfileDefaults{DefaultModelId: strPtr("dm")},
		TitleProviderId:       strPtr(prov.ID.String()),
		TitleModelId:          strPtr("tm"),
		TitleGuide:            strPtr("tg"),
		TitleProviderKind:     strPtr(TitleProviderKindAppleFoundation),
		Description:           strPtr("desc"),
		ParentOnly:            boolPtr(true),
		Favorite:              boolPtr(true),
	}))
	if err != nil {
		t.Fatalf("set every field: %v", err)
	}
	got := set.Msg.Profile
	for field, pair := range map[string][2]string{
		"system_message":          {got.GetSystemMessage(), "sys"},
		"default_user_message":    {got.GetDefaultUserMessage(), "dum"},
		"compression_guide":       {got.GetCompressionGuide(), "guide"},
		"welcome_message":         {got.GetWelcomeMessage(), "welcome"},
		"parent_profile_id":       {got.GetParentProfileId(), parent.ID.String()},
		"compression_provider_id": {got.GetCompressionProviderId(), prov.ID.String()},
		"compression_model_id":    {got.GetCompressionModelId(), "cm"},
		"default_model_id":        {got.GetDefaultSettings().GetDefaultModelId(), "dm"},
		"title_provider_id":       {got.GetTitleProviderId(), prov.ID.String()},
		"title_model_id":          {got.GetTitleModelId(), "tm"},
		"title_guide":             {got.GetTitleGuide(), "tg"},
		"title_provider_kind":     {got.GetTitleProviderKind(), TitleProviderKindAppleFoundation},
		"description":             {got.GetDescription(), "desc"},
	} {
		if pair[0] != pair[1] {
			t.Errorf("after set, %s = %q want %q", field, pair[0], pair[1])
		}
	}
	if got.GetCompressionMode() != psmithv1.CompressionMode_COMPRESSION_MODE_APPEND {
		t.Errorf("compression_mode = %v want APPEND", got.GetCompressionMode())
	}
	if !got.ParentOnly || !got.Favorite {
		t.Errorf("parent_only=%v favorite=%v, want both true", got.ParentOnly, got.Favorite)
	}

	cleared, err := svc.UpdateProfile(ctx, connect.NewRequest(&psmithv1.UpdateProfileRequest{
		Id: p.ID.String(),
		// A value sent alongside its own clear must lose to the clear.
		SystemMessage: strPtr("ignored"),
		ClearFields: []string{
			fieldSystemMessage, fieldDefaultUserMessage, fieldCompressionGuide, fieldCompressionMode,
			fieldCompressionProvider, fieldCompressionModelID, fieldDefaultSettings, fieldTitleProvider,
			fieldTitleModelID, fieldTitleGuide, fieldTitleProviderKind, fieldDescription,
			fieldWelcomeMessage, fieldParentProfileID,
		},
	}))
	if err != nil {
		t.Fatalf("clear every field: %v", err)
	}
	c := cleared.Msg.Profile
	if c.SystemMessage != nil || c.DefaultUserMessage != nil || c.CompressionGuide != nil ||
		c.WelcomeMessage != nil || c.ParentProfileId != nil || c.CompressionMode != nil ||
		c.CompressionProviderId != nil || c.CompressionModelId != nil || c.DefaultSettings != nil ||
		c.TitleProviderId != nil || c.TitleModelId != nil || c.TitleGuide != nil || c.TitleProviderKind != nil {
		t.Errorf("a cleared field survived: %+v", c)
	}
	if c.Description != "" {
		t.Errorf("description = %q, clear maps to the empty string", c.Description)
	}
	if !c.ParentOnly || !c.Favorite {
		t.Error("clearing other fields must not reset parent_only or favorite")
	}

	row := mustGetProfile(t, q, p.ID)
	if row.SystemMessage != nil || row.ParentProfileID != nil || row.DefaultSettings != nil || row.TitleProviderKind != nil {
		t.Errorf("stored row still carries cleared values: %+v", row)
	}
}

func TestService_UpdateProfile_EmptyTitleProviderKindClears(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	alice := mustCreateUser(t, q, "alice")
	p := mustProfile(t, q, alice.ID, "p", nil)
	kind := TitleProviderKindAppleFoundation
	if err := q.UpdateProfileTitleProviderKind(context.Background(), store.UpdateProfileTitleProviderKindParams{ID: p.ID, TitleProviderKind: &kind}); err != nil {
		t.Fatalf("seed kind: %v", err)
	}

	resp, err := svc.UpdateProfile(ctxAs(alice), connect.NewRequest(&psmithv1.UpdateProfileRequest{Id: p.ID.String(), TitleProviderKind: strPtr("")}))
	if err != nil {
		t.Fatalf("UpdateProfile: %v", err)
	}
	if resp.Msg.Profile.TitleProviderKind != nil {
		t.Errorf("title_provider_kind = %q, an empty string should clear it", resp.Msg.Profile.GetTitleProviderKind())
	}
}

func TestService_UpdateProfile_RejectsBadReferences(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	alice := mustCreateUser(t, q, "alice")
	bob := mustCreateUser(t, q, "bob")
	bobProfile := mustProfile(t, q, bob.ID, "bobs", nil)
	bobProv := mustCreateProvider(t, q, bob.ID)
	p := mustProfile(t, q, alice.ID, "p", nil)

	cases := []struct {
		name string
		req  *psmithv1.UpdateProfileRequest
		code connect.Code
	}{
		{"parent not a uuid", &psmithv1.UpdateProfileRequest{ParentProfileId: strPtr("nope")}, connect.CodeInvalidArgument},
		{"parent owned by another", &psmithv1.UpdateProfileRequest{ParentProfileId: strPtr(bobProfile.ID.String())}, connect.CodeNotFound},
		{"parent missing", &psmithv1.UpdateProfileRequest{ParentProfileId: strPtr(uuid.NewString())}, connect.CodeNotFound},
		{"compression mode unspecified", &psmithv1.UpdateProfileRequest{CompressionMode: modePtr(psmithv1.CompressionMode_COMPRESSION_MODE_UNSPECIFIED)}, connect.CodeInvalidArgument},
		{"compression provider not a uuid", &psmithv1.UpdateProfileRequest{CompressionProviderId: strPtr("nope")}, connect.CodeInvalidArgument},
		{"title provider not a uuid", &psmithv1.UpdateProfileRequest{TitleProviderId: strPtr("nope")}, connect.CodeInvalidArgument},
		{"title provider owned by another", &psmithv1.UpdateProfileRequest{TitleProviderId: strPtr(bobProv.ID.String())}, connect.CodeInvalidArgument},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.req.Id = p.ID.String()
			_, err := svc.UpdateProfile(ctxAs(alice), connect.NewRequest(tc.req))
			assertCode(t, err, tc.code)
		})
	}

	row := mustGetProfile(t, q, p.ID)
	if row.ParentProfileID != nil || row.CompressionMode != nil || row.CompressionProviderID != nil || row.TitleProviderID != nil {
		t.Errorf("a rejected reference was stored: %+v", row)
	}
}

func TestService_UpdateProfile_DatabaseFaults(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	alice := mustCreateUser(t, q, "alice")
	prov := mustCreateProvider(t, q, alice.ID)
	parent := mustProfile(t, q, alice.ID, "parent", nil)
	p := mustProfile(t, q, alice.ID, "p", nil)

	type req = psmithv1.UpdateProfileRequest
	clear := func(field string) *req { return &req{ClearFields: []string{field}} }
	cases := []struct {
		name  string
		query string
		skip  int
		req   *req
	}{
		{"ownership fetch", "GetProfileByID", 0, &req{}},
		{"name", "UpdateProfileName", 0, &req{Name: strPtr("n")}},
		{"system_message clear", "UpdateProfileSystemMessage", 0, clear(fieldSystemMessage)},
		{"system_message set", "UpdateProfileSystemMessage", 0, &req{SystemMessage: strPtr("s")}},
		{"default_user_message clear", "UpdateProfileDefaultUserMessage", 0, clear(fieldDefaultUserMessage)},
		{"default_user_message set", "UpdateProfileDefaultUserMessage", 0, &req{DefaultUserMessage: strPtr("s")}},
		{"compression_guide clear", "UpdateProfileCompressionGuide", 0, clear(fieldCompressionGuide)},
		{"compression_guide set", "UpdateProfileCompressionGuide", 0, &req{CompressionGuide: strPtr("s")}},
		{"welcome_message clear", "UpdateProfileWelcomeMessage", 0, clear(fieldWelcomeMessage)},
		{"welcome_message set", "UpdateProfileWelcomeMessage", 0, &req{WelcomeMessage: strPtr("s")}},
		{"parent clear", "UpdateProfileParentProfileID", 0, clear(fieldParentProfileID)},
		{"parent set", "UpdateProfileParentProfileID", 0, &req{ParentProfileId: strPtr(parent.ID.String())}},
		// The first two reads are the ownership checks on the profile and on
		// its prospective parent; the third is the cycle walk.
		{"parent cycle walk", "GetProfileByID", 2, &req{ParentProfileId: strPtr(parent.ID.String())}},
		{"compression_mode clear", "UpdateProfileCompressionMode", 0, clear(fieldCompressionMode)},
		{"compression_mode set", "UpdateProfileCompressionMode", 0, &req{CompressionMode: modePtr(psmithv1.CompressionMode_COMPRESSION_MODE_REPLACE)}},
		{"compression_provider clear", "UpdateProfileCompressionProviderID", 0, clear(fieldCompressionProvider)},
		{"compression_provider set", "UpdateProfileCompressionProviderID", 0, &req{CompressionProviderId: strPtr(prov.ID.String())}},
		{"compression_provider lookup", "GetUserModelProvider", 0, &req{CompressionProviderId: strPtr(prov.ID.String())}},
		{"compression_model clear", "UpdateProfileCompressionModelID", 0, clear(fieldCompressionModelID)},
		{"compression_model set", "UpdateProfileCompressionModelID", 0, &req{CompressionModelId: strPtr("m")}},
		{"default_settings clear", "UpdateProfileDefaultSettings", 0, clear(fieldDefaultSettings)},
		{"default_settings set", "UpdateProfileDefaultSettings", 0, &req{DefaultSettings: &psmithv1.ProfileDefaults{DefaultModelId: strPtr("m")}}},
		{"title_provider clear", "UpdateProfileTitleProviderID", 0, clear(fieldTitleProvider)},
		{"title_provider set", "UpdateProfileTitleProviderID", 0, &req{TitleProviderId: strPtr(prov.ID.String())}},
		{"title_provider lookup", "GetUserModelProvider", 0, &req{TitleProviderId: strPtr(prov.ID.String())}},
		{"title_model clear", "UpdateProfileTitleModelID", 0, clear(fieldTitleModelID)},
		{"title_model set", "UpdateProfileTitleModelID", 0, &req{TitleModelId: strPtr("m")}},
		{"title_guide clear", "UpdateProfileTitleGuide", 0, clear(fieldTitleGuide)},
		{"title_guide set", "UpdateProfileTitleGuide", 0, &req{TitleGuide: strPtr("g")}},
		{"title_provider_kind clear", "UpdateProfileTitleProviderKind", 0, clear(fieldTitleProviderKind)},
		{"title_provider_kind empty", "UpdateProfileTitleProviderKind", 0, &req{TitleProviderKind: strPtr("")}},
		{"title_provider_kind set", "UpdateProfileTitleProviderKind", 0, &req{TitleProviderKind: strPtr(TitleProviderKindAppleFoundation)}},
		{"description clear", "UpdateProfileDescription", 0, clear(fieldDescription)},
		{"description set", "UpdateProfileDescription", 0, &req{Description: strPtr("d")}},
		{"parent_only", "UpdateProfileParentOnly", 0, &req{ParentOnly: boolPtr(true)}},
		{"favorite", "UpdateProfileFavorite", 0, &req{Favorite: boolPtr(true)}},
		{"re-read", "GetProfileByID", 1, &req{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.req.Id = p.ID.String()
			_, err := faultSvc(pool, tc.query, tc.skip).UpdateProfile(ctxAs(alice), connect.NewRequest(tc.req))
			assertCode(t, err, connect.CodeInternal)
			assertInjected(t, err)
		})
	}
}

// --- parent chain walk -----------------------------------------------------

func TestParentChainContains(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	ctx := context.Background()
	alice := mustCreateUser(t, q, "alice")
	setParent := func(id uuid.UUID, parent *uuid.UUID) {
		t.Helper()
		if err := q.UpdateProfileParentProfileID(ctx, store.UpdateProfileParentProfileIDParams{ID: id, ParentProfileID: parent}); err != nil {
			t.Fatalf("set parent: %v", err)
		}
	}

	t.Run("needle above start", func(t *testing.T) {
		root := mustProfile(t, q, alice.ID, "root", nil)
		mid := mustProfile(t, q, alice.ID, "mid", &root.ID)
		leaf := mustProfile(t, q, alice.ID, "leaf", &mid.ID)
		got, err := svc.parentChainContains(ctx, leaf.ID, root.ID)
		if err != nil || !got {
			t.Errorf("got (%v, %v), want (true, nil)", got, err)
		}
	})

	t.Run("start does not exist", func(t *testing.T) {
		got, err := svc.parentChainContains(ctx, uuid.New(), uuid.New())
		if err != nil || got {
			t.Errorf("got (%v, %v), want (false, nil)", got, err)
		}
	})

	// A loop already in the data must end the walk without claiming the
	// needle is in it.
	t.Run("stored cycle that excludes the needle", func(t *testing.T) {
		a := mustProfile(t, q, alice.ID, "cyc-a", nil)
		b := mustProfile(t, q, alice.ID, "cyc-b", &a.ID)
		setParent(a.ID, &b.ID)
		got, err := svc.parentChainContains(ctx, a.ID, uuid.New())
		if err != nil || got {
			t.Errorf("got (%v, %v), want (false, nil)", got, err)
		}
	})

	t.Run("needle beyond the hop limit is not found", func(t *testing.T) {
		root := mustProfile(t, q, alice.ID, "deep-root", nil)
		cur := root
		for i := 0; i < 8; i++ {
			cur = mustProfile(t, q, alice.ID, fmt.Sprintf("deep-%d", i), &cur.ID)
		}
		got, err := svc.parentChainContains(ctx, cur.ID, root.ID)
		if err != nil || got {
			t.Errorf("got (%v, %v), want (false, nil): root is nine rows up, past the 8-hop guard", got, err)
		}
	})

	t.Run("query error", func(t *testing.T) {
		pool := testutil.Pool(t)
		_, err := faultSvc(pool, "GetProfileByID", 0).parentChainContains(ctx, uuid.New(), uuid.New())
		assertInjected(t, err)
	})
}

// --- SetDefaultProfile / SetProfilePlugins ---------------------------------

func TestService_TransactionsNeedAPool(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	alice := mustCreateUser(t, q, "alice")
	p := mustProfile(t, q, alice.ID, "p", nil)
	ctx := ctxAs(alice)
	plugins := []*psmithv1.ProfilePlugin{{PluginName: "text_injector", Config: []byte(`{"system_prefix":"x"}`)}}

	t.Run("SetProfilePlugins without a pool is unimplemented", func(t *testing.T) {
		_, err := NewService(q, nil, crypto.Nop{}).SetProfilePlugins(ctx, connect.NewRequest(&psmithv1.SetProfilePluginsRequest{
			ProfileId: p.ID.String(), Plugins: plugins,
		}))
		assertCode(t, err, connect.CodeUnimplemented)
	})

	dead := NewService(q, closedPool(t, pool), crypto.Nop{})
	t.Run("SetProfilePlugins begin failure", func(t *testing.T) {
		_, err := dead.SetProfilePlugins(ctx, connect.NewRequest(&psmithv1.SetProfilePluginsRequest{
			ProfileId: p.ID.String(), Plugins: plugins,
		}))
		assertCode(t, err, connect.CodeInternal)
	})
	t.Run("SetDefaultProfile begin failure", func(t *testing.T) {
		_, err := dead.SetDefaultProfile(ctx, connect.NewRequest(&psmithv1.SetDefaultProfileRequest{ProfileId: p.ID.String()}))
		assertCode(t, err, connect.CodeInternal)
		if mustGetProfile(t, q, p.ID).IsDefault {
			t.Error("profile became the default although the transaction never began")
		}
	})

	rows, err := q.ListProfilePlugins(context.Background(), p.ID)
	if err != nil {
		t.Fatalf("ListProfilePlugins: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("failed SetProfilePlugins calls left %d rows", len(rows))
	}
}

// An encryption failure happens after the old pipeline was cleared inside the
// transaction, so the rollback is what keeps the existing rows.
func TestService_SetProfilePlugins_EncryptFailureKeepsOldPipeline(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	alice := mustCreateUser(t, q, "alice")
	p := mustProfile(t, q, alice.ID, "p", nil)
	mustAttachPlugin(t, q, p.ID, 0, "text_injector", `{"system_prefix":"old"}`)

	svc := NewService(q, pool, brokenCipher{encrypt: true})
	_, err := svc.SetProfilePlugins(ctxAs(alice), connect.NewRequest(&psmithv1.SetProfilePluginsRequest{
		ProfileId: p.ID.String(),
		Plugins:   []*psmithv1.ProfilePlugin{{PluginName: "lettered_choices", Config: []byte(`{}`)}},
	}))
	assertCode(t, err, connect.CodeInternal)
	if !errors.Is(err, errCipher) {
		t.Errorf("err = %v, want the cipher failure", err)
	}

	rows, err := q.ListProfilePlugins(context.Background(), p.ID)
	if err != nil {
		t.Fatalf("ListProfilePlugins: %v", err)
	}
	if len(rows) != 1 || rows[0].PluginName != "text_injector" || string(rows[0].ConfigEncrypted) != `{"system_prefix":"old"}` {
		t.Errorf("old pipeline was not preserved: %+v", rows)
	}
}

func TestService_GetProfilePlugins_DecryptFailure(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	alice := mustCreateUser(t, q, "alice")
	p := mustProfile(t, q, alice.ID, "p", nil)
	mustAttachPlugin(t, q, p.ID, 0, "text_injector", `{"system_prefix":"x"}`)

	svc := NewService(q, pool, brokenCipher{decrypt: true})
	_, err := svc.GetProfilePlugins(ctxAs(alice), connect.NewRequest(&psmithv1.GetProfilePluginsRequest{ProfileId: p.ID.String()}))
	assertCode(t, err, connect.CodeInternal)
	if err == nil || !strings.Contains(err.Error(), "plugins[0]") {
		t.Errorf("err = %v, want it to name the failing row", err)
	}
}

// --- user plugin settings --------------------------------------------------

func TestUserPluginSettings_RoundTripSealedAndPerUser(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	svc := NewService(q, pool, markingCipher{})
	alice := mustCreateUser(t, q, "alice")
	bob := mustCreateUser(t, q, "bob")
	ctx := ctxAs(alice)

	// Nothing stored yet reads as an empty object, not an error.
	empty, err := svc.GetUserPluginSettings(ctx, connect.NewRequest(&psmithv1.GetUserPluginSettingsRequest{PluginName: "brave_search"}))
	if err != nil {
		t.Fatalf("Get before any write: %v", err)
	}
	if s := empty.Msg.Settings; s.PluginName != "brave_search" || string(s.Config) != "{}" {
		t.Errorf("unset settings = %+v, want brave_search with {}", s)
	}

	cfg := []byte(`{"api_key":"BSA-alice"}`)
	up, err := svc.UpsertUserPluginSettings(ctx, connect.NewRequest(&psmithv1.UpsertUserPluginSettingsRequest{PluginName: "brave_search", Config: cfg}))
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if s := up.Msg.Settings; s.PluginName != "brave_search" || string(s.Config) != string(cfg) {
		t.Errorf("upsert echo = %+v, want the plaintext config back", s)
	}

	stored, err := q.GetUserPluginSettings(context.Background(), store.GetUserPluginSettingsParams{UserID: alice.ID, PluginName: "brave_search"})
	if err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if want := "sealed:" + string(cfg); string(stored.ConfigEncrypted) != want {
		t.Errorf("config_encrypted = %q want %q", stored.ConfigEncrypted, want)
	}
	if strings.Contains(string(stored.Config), "BSA-alice") {
		t.Errorf("the key leaked into the plaintext column: %q", stored.Config)
	}

	got, err := svc.GetUserPluginSettings(ctx, connect.NewRequest(&psmithv1.GetUserPluginSettingsRequest{PluginName: "brave_search"}))
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(got.Msg.Settings.Config) != string(cfg) {
		t.Errorf("Get config = %q want %q", got.Msg.Settings.Config, cfg)
	}

	// A second write for the same plugin replaces; an empty config is stored
	// as an empty object.
	if _, err := svc.UpsertUserPluginSettings(ctx, connect.NewRequest(&psmithv1.UpsertUserPluginSettingsRequest{PluginName: "brave_search", Config: []byte(`{"api_key":"BSA-two"}`)})); err != nil {
		t.Fatalf("second Upsert: %v", err)
	}
	emptyUp, err := svc.UpsertUserPluginSettings(ctx, connect.NewRequest(&psmithv1.UpsertUserPluginSettingsRequest{PluginName: "text_injector"}))
	if err != nil {
		t.Fatalf("Upsert with no config: %v", err)
	}
	if string(emptyUp.Msg.Settings.Config) != "{}" {
		t.Errorf("empty config echoed as %q want {}", emptyUp.Msg.Settings.Config)
	}

	list, err := svc.ListUserPluginSettings(ctx, connect.NewRequest(&psmithv1.ListUserPluginSettingsRequest{}))
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	byName := map[string]string{}
	for _, s := range list.Msg.Settings {
		byName[s.PluginName] = string(s.Config)
	}
	if len(byName) != 2 || byName["brave_search"] != `{"api_key":"BSA-two"}` || byName["text_injector"] != "{}" {
		t.Errorf("List = %v", byName)
	}

	bobList, err := svc.ListUserPluginSettings(ctxAs(bob), connect.NewRequest(&psmithv1.ListUserPluginSettingsRequest{}))
	if err != nil {
		t.Fatalf("List as bob: %v", err)
	}
	if len(bobList.Msg.Settings) != 0 {
		t.Errorf("bob sees alice's settings: %+v", bobList.Msg.Settings)
	}
	bobGet, err := svc.GetUserPluginSettings(ctxAs(bob), connect.NewRequest(&psmithv1.GetUserPluginSettingsRequest{PluginName: "brave_search"}))
	if err != nil {
		t.Fatalf("Get as bob: %v", err)
	}
	if string(bobGet.Msg.Settings.Config) != "{}" {
		t.Errorf("bob read alice's key: %q", bobGet.Msg.Settings.Config)
	}
}

func TestUserPluginSettings_Validation(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	alice := mustCreateUser(t, q, "alice")
	ctx := ctxAs(alice)

	_, err := svc.GetUserPluginSettings(ctx, connect.NewRequest(&psmithv1.GetUserPluginSettingsRequest{}))
	assertCode(t, err, connect.CodeInvalidArgument)

	for name, req := range map[string]*psmithv1.UpsertUserPluginSettingsRequest{
		"missing name":    {Config: []byte(`{}`)},
		"unknown plugin":  {PluginName: "no_such_plugin", Config: []byte(`{}`)},
		"malformed json":  {PluginName: "brave_search", Config: []byte(`{not json`)},
		"rejected config": {PluginName: "brave_search", Config: []byte(`{"safesearch":"sometimes"}`)},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := svc.UpsertUserPluginSettings(ctx, connect.NewRequest(req))
			assertCode(t, err, connect.CodeInvalidArgument)
		})
	}

	rows, err := q.ListUserPluginSettings(context.Background(), alice.ID)
	if err != nil {
		t.Fatalf("ListUserPluginSettings: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("rejected upserts stored %d rows", len(rows))
	}
}

func TestUserPluginSettings_Failures(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	alice := mustCreateUser(t, q, "alice")
	ctx := ctxAs(alice)
	upsert := connect.NewRequest(&psmithv1.UpsertUserPluginSettingsRequest{PluginName: "brave_search", Config: []byte(`{"api_key":"k"}`)})
	get := connect.NewRequest(&psmithv1.GetUserPluginSettingsRequest{PluginName: "brave_search"})
	list := connect.NewRequest(&psmithv1.ListUserPluginSettingsRequest{})

	t.Run("encrypt failure stores nothing", func(t *testing.T) {
		_, err := NewService(q, pool, brokenCipher{encrypt: true}).UpsertUserPluginSettings(ctx, upsert)
		assertCode(t, err, connect.CodeInternal)
		rows, lerr := q.ListUserPluginSettings(context.Background(), alice.ID)
		if lerr != nil || len(rows) != 0 {
			t.Errorf("rows after failed encrypt = %d (err %v)", len(rows), lerr)
		}
	})
	t.Run("upsert query", func(t *testing.T) {
		_, err := faultSvc(pool, "UpsertUserPluginSettings", 0).UpsertUserPluginSettings(ctx, upsert)
		assertCode(t, err, connect.CodeInternal)
		assertInjected(t, err)
	})
	t.Run("get query", func(t *testing.T) {
		_, err := faultSvc(pool, "GetUserPluginSettings", 0).GetUserPluginSettings(ctx, get)
		assertCode(t, err, connect.CodeInternal)
		assertInjected(t, err)
	})
	t.Run("list query", func(t *testing.T) {
		_, err := faultSvc(pool, "ListUserPluginSettings", 0).ListUserPluginSettings(ctx, list)
		assertCode(t, err, connect.CodeInternal)
		assertInjected(t, err)
	})

	if _, err := NewService(q, pool, crypto.Nop{}).UpsertUserPluginSettings(ctx, upsert); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	undecryptable := NewService(q, pool, brokenCipher{decrypt: true})
	t.Run("get decrypt failure", func(t *testing.T) {
		_, err := undecryptable.GetUserPluginSettings(ctx, get)
		assertCode(t, err, connect.CodeInternal)
		if !errors.Is(err, errCipher) {
			t.Errorf("err = %v, want the cipher failure", err)
		}
	})
	t.Run("list decrypt failure names the plugin", func(t *testing.T) {
		_, err := undecryptable.ListUserPluginSettings(ctx, list)
		assertCode(t, err, connect.CodeInternal)
		if err == nil || !strings.Contains(err.Error(), "brave_search") {
			t.Errorf("err = %v, want it to name brave_search", err)
		}
	})
}

// --- pure conversions ------------------------------------------------------

func TestCompressionModeConversions(t *testing.T) {
	t.Parallel()
	for mode, want := range map[psmithv1.CompressionMode]string{
		psmithv1.CompressionMode_COMPRESSION_MODE_REPLACE: "REPLACE",
		psmithv1.CompressionMode_COMPRESSION_MODE_APPEND:  "APPEND",
	} {
		got, err := compressionModeToString(mode)
		if err != nil || got != want {
			t.Errorf("compressionModeToString(%v) = (%q, %v) want %q", mode, got, err, want)
		}
		if back := compressionModeFromString(want); back != mode {
			t.Errorf("compressionModeFromString(%q) = %v want %v", want, back, mode)
		}
	}
	if _, err := compressionModeToString(psmithv1.CompressionMode_COMPRESSION_MODE_UNSPECIFIED); err == nil {
		t.Error("unspecified mode should be rejected")
	}
	if _, err := compressionModeToString(psmithv1.CompressionMode(42)); err == nil || !strings.Contains(err.Error(), "unknown compression_mode") {
		t.Errorf("out-of-range mode err = %v", err)
	}
	if got := compressionModeFromString("SOMETHING_ELSE"); got != psmithv1.CompressionMode_COMPRESSION_MODE_UNSPECIFIED {
		t.Errorf("unknown stored mode = %v want UNSPECIFIED", got)
	}
}

func TestIsFKViolation(t *testing.T) {
	t.Parallel()
	if isFKViolation(nil) {
		t.Error("nil is not a violation")
	}
	if isFKViolation(errors.New("plain")) {
		t.Error("an error with no SQLSTATE is not a violation")
	}
	if !isFKViolation(fmt.Errorf("wrapped: %w", &pgconn.PgError{Code: "23503"})) {
		t.Error("a wrapped 23503 should be recognised")
	}
	if isFKViolation(&pgconn.PgError{Code: "23505"}) {
		t.Error("a unique violation is not a foreign-key violation")
	}
}

func TestAttachRequiredCaps_BestEffort(t *testing.T) {
	t.Parallel()
	svc, q := newTestSvc(t)
	alice := mustCreateUser(t, q, "alice")
	p := mustProfile(t, q, alice.ID, "p", nil)
	mustAttachPlugin(t, q, p.ID, 0, "mcp", `{"transport":"stdio","command":"true"}`)
	ctx := context.Background()

	svc.attachRequiredCaps(ctx, nil)

	ok := &psmithv1.Profile{Id: p.ID.String()}
	svc.attachRequiredCaps(ctx, ok)
	if !ok.GetRequiredModelCapabilities().GetToolUse() {
		t.Errorf("mcp should require tool use, got %+v", ok.RequiredModelCapabilities)
	}

	for name, id := range map[string]string{"unparseable id": "nope", "missing profile": uuid.NewString()} {
		proto := &psmithv1.Profile{Id: id}
		svc.attachRequiredCaps(ctx, proto)
		if proto.RequiredModelCapabilities != nil {
			t.Errorf("%s: capabilities should stay unset, got %+v", name, proto.RequiredModelCapabilities)
		}
	}
}

func TestPluginDescriptorConversions(t *testing.T) {
	t.Parallel()

	if got := deviceFactKeyToProto("not_a_fact"); got != psmithv1.DeviceFactKey_DEVICE_FACT_KEY_UNSPECIFIED {
		t.Errorf("unknown fact key = %v", got)
	}
	if got := configFieldTypeToProto(pluginapi.ConfigFieldType("mystery")); got != psmithv1.ConfigField_TYPE_UNSPECIFIED {
		t.Errorf("unknown field type = %v", got)
	}

	pt := pluginTypeToProto(pluginapi.TypeDescriptor{
		Name:                 "demo",
		DisplayName:          "Demo",
		RequestedDeviceFacts: []string{pluginapi.DeviceFactKeyTimezone, "not_a_fact", pluginapi.DeviceFactKeyLocale},
		ConfigFields: []pluginapi.ConfigField{
			{Name: "count", Type: pluginapi.ConfigFieldNumber, Default: 3},
			{Name: "unsupported_default", Type: pluginapi.ConfigFieldText, Default: make(chan int)},
			{Name: "extra", Type: pluginapi.ConfigFieldTextarea, Merge: pluginapi.MergeAppendString},
			{Name: "rows", Type: pluginapi.ConfigFieldList, ItemFields: []pluginapi.ConfigField{
				{Name: "id", Type: pluginapi.ConfigFieldAutoID, ItemFields: []pluginapi.ConfigField{{Name: "nested"}}},
			}},
		},
	})
	wantFacts := []psmithv1.DeviceFactKey{psmithv1.DeviceFactKey_DEVICE_FACT_KEY_TIMEZONE, psmithv1.DeviceFactKey_DEVICE_FACT_KEY_LOCALE}
	if len(pt.RequestedDeviceFacts) != 2 || pt.RequestedDeviceFacts[0] != wantFacts[0] || pt.RequestedDeviceFacts[1] != wantFacts[1] {
		t.Errorf("requested facts = %v, unknown keys should be dropped and order kept", pt.RequestedDeviceFacts)
	}
	if pt.Panel != nil {
		t.Error("panel should be unset for a plugin that provides none")
	}
	fields := map[string]*psmithv1.ConfigField{}
	for _, f := range pt.ConfigFields {
		fields[f.Name] = f
	}
	var n int
	if err := json.Unmarshal([]byte(fields["count"].DefaultJson), &n); err != nil || n != 3 {
		t.Errorf("count default_json = %q", fields["count"].DefaultJson)
	}
	if fields["unsupported_default"].DefaultJson != "" {
		t.Errorf("an unmarshalable default should read as no default, got %q", fields["unsupported_default"].DefaultJson)
	}
	if fields["extra"].Merge != psmithv1.ConfigField_MERGE_APPEND_STRING || fields["count"].Merge != psmithv1.ConfigField_MERGE_REPLACE {
		t.Errorf("merge modes: extra=%v count=%v", fields["extra"].Merge, fields["count"].Merge)
	}
	items := fields["rows"].ItemFields
	if len(items) != 1 || items[0].Type != psmithv1.ConfigField_AUTO_ID {
		t.Fatalf("item fields = %+v", items)
	}
	if len(items[0].ItemFields) != 0 {
		t.Error("list schemas are one level deep; a nested item schema must not be carried")
	}

	panel := pluginTypeToProto(pluginapi.TypeDescriptor{
		Name:         "with_panel",
		Capabilities: pluginapi.Capabilities{PanelProvider: true},
		Panel:        pluginapi.PanelDescriptor{Title: "Files", SFSymbol: "folder", Subtitle: "Attach"},
	}).Panel
	if panel == nil || panel.Title != "Files" || panel.SfSymbol != "folder" || panel.Subtitle != "Attach" {
		t.Errorf("panel = %+v", panel)
	}
}
