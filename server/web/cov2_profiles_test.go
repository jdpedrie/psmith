package web

import (
	"bytes"
	"encoding/base64"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
)

func (w cov2World) modelsTab(t *testing.T, id string) string {
	t.Helper()
	return wantStatus(t, w.get(w.h.handleProfileModels, "/settings/profiles/"+id+"/models", map[string]string{"id": id}), http.StatusOK)
}

func cov2Bundle(t *testing.T, b *psmithv1.ProfileBundle) []byte {
	t.Helper()
	raw, err := proto.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return append(append([]byte{}, bundleMagic...), raw...)
}

func (w cov2World) upload(t *testing.T, name string, payload []byte, fields map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	if name != "" {
		fw, err := mw.CreateFormFile("file", name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write(payload)
	}
	_ = mw.Close()
	req := httptest.NewRequest("POST", "/settings/profiles/import", &buf).WithContext(w.ctx)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return do(w.h.handleProfileImport, req)
}

// A blank max-tokens field names the nearest layer that sets one: the
// parent profile, then the model, then the provider.
func TestCov2ModelsTabCreditsTheLayerABlankFieldInheritsFrom(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	pid := w.provider(t, "Acme", "m-1", "Model One")
	ref := modelValue(pid, "m-1")
	mid := "m-1"
	base := w.profile(t, &psmithv1.CreateProfileRequest{Name: "Base"})
	w.updateProfile(t, &psmithv1.UpdateProfileRequest{Id: base, DefaultSettings: &psmithv1.ProfileDefaults{DefaultProviderId: &pid, DefaultModelId: &mid}})
	kid := w.profile(t, &psmithv1.CreateProfileRequest{Name: "Kid", ParentProfileId: &base})

	body := w.modelsTab(t, kid)
	mustContain(t, body, `placeholder="Model default"`, "Inherit (Model One)",
		"Leave a slot on Inherit to use what Base picks.", `<optgroup label="Acme">`)

	if _, err := w.models.UpdateUserModelProvider(w.ctx, connect.NewRequest(&psmithv1.UpdateUserModelProviderRequest{
		Id: pid, DefaultSettings: &psmithv1.CallSettings{MaxOutputTokens: proto.Int32(1000)},
	})); err != nil {
		t.Fatalf("UpdateUserModelProvider: %v", err)
	}
	mustContain(t, w.modelsTab(t, kid), `placeholder="1,000 from Acme"`)

	if _, err := w.models.UpdateUserModel(w.ctx, connect.NewRequest(&psmithv1.UpdateUserModelRequest{
		UserModelProviderId: pid, ModelId: mid, DefaultSettings: &psmithv1.CallSettings{MaxOutputTokens: proto.Int32(2000)},
	})); err != nil {
		t.Fatalf("UpdateUserModel: %v", err)
	}
	mustContain(t, w.modelsTab(t, kid), `placeholder="2,000 from Model One"`)

	replace := psmithv1.CompressionMode_COMPRESSION_MODE_REPLACE
	w.updateProfile(t, &psmithv1.UpdateProfileRequest{Id: base, CompressionMode: &replace, DefaultSettings: &psmithv1.ProfileDefaults{
		DefaultProviderId: &pid, DefaultModelId: &mid,
		CallSettings: &psmithv1.CallSettings{Temperature: proto.Float64(0.7), MaxOutputTokens: proto.Int32(4096), ExplicitCache: proto.Bool(true)},
	}})
	body = w.modelsTab(t, kid)
	mustContain(t, body, `placeholder="4,096 from Base"`, `placeholder="0.7"`, "Inherit (On)")
	if strings.Contains(body, "Reset temperature") {
		t.Error("a profile with no temperature of its own offers to reset it")
	}

	// The profile's own values fill the fields, over what it inherits.
	app := psmithv1.CompressionMode_COMPRESSION_MODE_APPEND
	w.updateProfile(t, &psmithv1.UpdateProfileRequest{Id: kid, CompressionMode: &app, DefaultSettings: &psmithv1.ProfileDefaults{
		CallSettings: &psmithv1.CallSettings{Temperature: proto.Float64(0.25), MaxOutputTokens: proto.Int32(512)},
	}})
	body = w.modelsTab(t, kid)
	mustContain(t, body, `name="temperature" class="field num" value="0.25"`, `value="512"`,
		"Reset temperature to inherited 0.7", `name="compression_mode" value="APPEND" checked`)

	body = w.modelsTab(t, base)
	mustContain(t, body, `name="compression_mode" value="REPLACE" checked`, "With no title model set, auto-titling is off.",
		`<option value="`+ref+`" selected>Model One</option>`)
	if strings.Contains(body, "Leave a slot on Inherit") {
		t.Error("a root profile's slot note talks about a parent")
	}
}

// A refused save keeps what was picked in the grouped model menus, and a
// good one stores the caching choice.
func TestCov2ModelsSaveKeepsPicksAndStoresCaching(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	pid := w.provider(t, "Acme", "m-1", "Model One")
	w.model(t, pid, "m-2", "Model Two")
	id := w.profile(t, &psmithv1.CreateProfileRequest{Name: "Demo"})
	here := map[string]string{"id": id}
	two := modelValue(pid, "m-2")

	body := w.shown(t, w.post(w.h.handleProfileModelsSave, "/", here, url.Values{"reply_model": {two}, "max_output_tokens": {"lots"}}))
	mustContain(t, body, "Max output tokens is a whole number above 0.", `<option value="`+two+`" selected>Model Two</option>`)
	body = w.shown(t, w.post(w.h.handleProfileModelsSave, "/", here, url.Values{"max_output_tokens": {"-4"}}))
	mustContain(t, body, "Max output tokens is a whole number above 0.")
	if d := w.loadProfile(t, id).GetDefaultSettings(); d.GetDefaultModelId() != "" || d.GetCallSettings().GetMaxOutputTokens() != 0 {
		t.Fatalf("a refused save stored %v", d)
	}

	rec := w.post(w.h.handleProfileModelsSave, "/", here, url.Values{"reply_model": {two}, "prompt_caching": {"on"}, "max_output_tokens": {"1,024"}})
	if rec.Code != http.StatusSeeOther || strings.Contains(rec.Header().Get("Location"), "shown=") {
		t.Fatalf("save = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	d := w.loadProfile(t, id).GetDefaultSettings()
	cs := d.GetCallSettings()
	if d.GetDefaultModelId() != "m-2" || cs.ExplicitCache == nil || !cs.GetExplicitCache() || cs.GetMaxOutputTokens() != 1024 {
		t.Errorf("stored defaults = %v", d)
	}
	mustContain(t, w.modelsTab(t, id), `<option value="on" selected>On</option>`)
}

// With the model list unreadable the Models tab still opens, with nothing
// to pick and nothing inherited.
func TestCov2ModelsTabWithoutTheModelList(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	pid := w.provider(t, "Acme", "m-1", "Model One")
	mid := "m-1"
	id := w.profile(t, &psmithv1.CreateProfileRequest{Name: "Demo"})
	w.updateProfile(t, &psmithv1.UpdateProfileRequest{Id: id, DefaultSettings: &psmithv1.ProfileDefaults{DefaultProviderId: &pid, DefaultModelId: &mid}})
	w.hideTable(t, "user_models")
	body := w.modelsTab(t, id)
	mustContain(t, body, `placeholder="Model default"`)
	if strings.Contains(body, "<optgroup") || strings.Contains(body, "Model One") {
		t.Error("models listed though the list couldn't be read")
	}
}

func TestCov2ImportReview(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)

	page := wantStatus(t, w.get(w.h.handleProfileImportPage, "/settings/profiles/import", nil), http.StatusOK)
	mustContain(t, page, `action="/settings/profiles/import"`, `type="file"`)

	// What won't resolve in this account is listed before anything is made.
	bundle := cov2Bundle(t, &psmithv1.ProfileBundle{ExportedBy: "ana", Profiles: []*psmithv1.BundledProfile{
		{Ref: "a", Name: "Base", DefaultModel: &psmithv1.ModelRef{ProviderType: "cohere", ModelId: "command"}},
		{Ref: "b", ParentRef: "a", Name: "Leaf", Plugins: []*psmithv1.BundledPlugin{{PluginName: "no_such_plugin"}}},
	}})
	body := w.shown(t, w.upload(t, "pair.psmithprofile", bundle, nil))
	mustContain(t, body, "pair.psmithprofile", "2 profiles · exported by ana",
		"Model provider &#34;cohere&#34; is not configured, so the default model was left unset.",
		"This server has no plugin called &#34;no_such_plugin&#34;, so it was skipped.")
	if n := w.count(t, `SELECT count(*) FROM profiles`); n != 0 {
		t.Fatalf("a review created %d profiles", n)
	}

	// A file that isn't a bundle is refused, and offers nothing to commit.
	body = w.shown(t, w.upload(t, "notes.txt", []byte("just some notes"), nil))
	mustContain(t, body, "not a Psmith profile bundle")
	if strings.Contains(body, `name="payload"`) {
		t.Error("a refused file still offers an import")
	}

	body = w.shown(t, w.upload(t, "", nil, map[string]string{"note": "no file"}))
	mustContain(t, body, "Choose a .psmithprofile file to import.")

	// Committing bytes that aren't a bundle says why.
	body = w.shown(t, w.post(w.h.handleProfileImport, "/", nil, url.Values{"payload": {base64.StdEncoding.EncodeToString([]byte("nope"))}}))
	mustContain(t, body, "not a Psmith profile bundle")

	req := httptest.NewRequest("POST", "/settings/profiles/import", strings.NewReader("x")).WithContext(w.ctx)
	req.Header.Set("Content-Type", "multipart/form-data")
	if rec := do(w.h.handleProfileImport, req); rec.Code != http.StatusBadRequest {
		t.Errorf("multipart with no boundary = %d", rec.Code)
	}
	if n := w.count(t, `SELECT count(*) FROM profiles`); n != 0 {
		t.Fatalf("refused imports created %d profiles", n)
	}

	// A review started from a profile's Share tab is shown there.
	id := w.profile(t, &psmithv1.CreateProfileRequest{Name: "Host"})
	req = httptest.NewRequest("POST", "/settings/profiles/import", strings.NewReader(url.Values{"from": {id}}.Encode())).WithContext(w.ctx)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	body = w.shown(t, do(w.h.handleProfileImport, req))
	mustContain(t, body, "Choose a .psmithprofile file to import.", "/settings/profiles/"+id+"/export")
}

func TestCov2BundleSummary(t *testing.T) {
	t.Parallel()
	two := cov2Bundle(t, &psmithv1.ProfileBundle{Profiles: []*psmithv1.BundledProfile{{Name: "a"}, {Name: "b"}}})
	for name, c := range map[string]struct {
		in   []byte
		want string
	}{
		"no header":       {[]byte("hello"), ""},
		"corrupt body":    {append(append([]byte{}, bundleMagic...), 0xff, 0xff, 0xff), ""},
		"two, no author":  {two, "2 profiles"},
		"header and none": {cov2Bundle(t, &psmithv1.ProfileBundle{ExportedBy: "ana"}), "0 profiles · exported by ana"},
	} {
		if got := bundleSummary(c.in); got != c.want {
			t.Errorf("%s: bundleSummary = %q, want %q", name, got, c.want)
		}
	}
}

func TestCov2ProfileListAndDefaults(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	pid := w.provider(t, "Acme", "m-1", "Model One")
	mid := "m-1"
	base := w.profile(t, &psmithv1.CreateProfileRequest{Name: "Base", ParentOnly: true})
	w.updateProfile(t, &psmithv1.UpdateProfileRequest{Id: base, DefaultSettings: &psmithv1.ProfileDefaults{DefaultProviderId: &pid, DefaultModelId: &mid}})
	kid := w.profile(t, &psmithv1.CreateProfileRequest{Name: "Kid", ParentProfileId: &base})

	ix, err := w.h.loadProfileIndex(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := ix.resolvedDefaultModel(ix.byID[kid]); got != modelValue(pid, mid) {
		t.Errorf("a child's default model = %q, want its parent's", got)
	}
	body := wantStatus(t, w.get(w.h.handleProfiles, "/settings/profiles", nil), http.StatusOK)
	mustContain(t, body, "Parent only.", "Inherits from Base.")

	if got := joinAnd(nil); got != "" {
		t.Errorf("joinAnd(nil) = %q", got)
	}
}

func TestCov2DeleteRefusalWording(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	inUse := connect.NewError(connect.CodeFailedPrecondition, errors.New("profile has dependent rows"))
	if got := w.h.deleteRefusal(w.ctx, uuid.NewString(), inUse); got != "This profile is still in use, so it can't be deleted." {
		t.Errorf("refusal for a profile that's gone = %q", got)
	}
	if got := w.h.deleteRefusal(w.ctx, uuid.NewString(), connect.NewError(connect.CodeInternal, errors.New("disk on fire"))); got != "disk on fire" {
		t.Errorf("refusal for another error = %q", got)
	}

	// A delete the database refuses for its own reasons is reported as is,
	// on the list, with the profile still there.
	id := w.profile(t, &psmithv1.CreateProfileRequest{Name: "Sticky"})
	w.failWrites(t, "profiles", "DELETE", "")
	rec := w.post(w.h.handleProfileDelete, "/", map[string]string{"id": id}, url.Values{"from": {"list"}})
	body := w.shown(t, rec)
	mustContain(t, body, "cov: injected write fault", "Sticky")
	if n := w.count(t, `SELECT count(*) FROM profiles WHERE id = $1`, id); n != 1 {
		t.Fatal("the refused delete removed the profile")
	}
}

// The default flag is written after the profile itself. When that second
// step fails the profile's page says so, and the profile is as saved.
func TestCov2DefaultFlagFailsAfterTheSave(t *testing.T) {
	t.Parallel()
	w := newCov2World(t)
	was := w.profile(t, &psmithv1.CreateProfileRequest{Name: "Was"})
	if _, err := w.prof.SetDefaultProfile(w.ctx, connect.NewRequest(&psmithv1.SetDefaultProfileRequest{ProfileId: was})); err != nil {
		t.Fatal(err)
	}
	plain := w.profile(t, &psmithv1.CreateProfileRequest{Name: "Plain"})
	w.failWrites(t, "profiles", "UPDATE", "NEW.is_default IS DISTINCT FROM OLD.is_default")

	body := w.shown(t, w.post(w.h.handleProfileCreate, "/", nil, url.Values{"name": {"Fresh"}, "default": {"true"}}))
	mustContain(t, body, "cov: injected write fault", `value="Fresh"`)
	if n := w.count(t, `SELECT count(*) FROM profiles WHERE name = 'Fresh' AND NOT is_default`); n != 1 {
		t.Fatalf("the profile wasn't kept without the flag: %d", n)
	}

	body = w.shown(t, w.post(w.h.handleProfileUpdate, "/", map[string]string{"id": plain}, url.Values{"name": {"Plainer"}, "default": {"true"}}))
	mustContain(t, body, "cov: injected write fault", `value="Plainer"`)
	body = w.shown(t, w.post(w.h.handleProfileUpdate, "/", map[string]string{"id": was}, url.Values{"name": {"Was"}}))
	mustContain(t, body, "cov: injected write fault")

	if p := w.loadProfile(t, was); !p.GetIsDefault() {
		t.Error("the default moved though every change to it was refused")
	}
	if p := w.loadProfile(t, plain); p.GetIsDefault() || p.GetName() != "Plainer" {
		t.Errorf("plain profile = %q default %v", p.GetName(), p.GetIsDefault())
	}
}
