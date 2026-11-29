package web

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
)

// Embedder, Langfuse and Speech: one server-side integration each, a config
// row with a write-only secret, a test, and a remove that confirms in place.

// embedderVM and langfuseVM are the legacy templates' shapes.
type embedderVM struct {
	Type            string
	BaseURL         string
	Model           string
	Dimensions      int32
	APIKeySet       bool
	Enabled         bool
	Types           []string
	UnembeddedCount int32
	WorkerActive    bool
	Result          *testVM
}

type langfuseVM struct {
	Host         string
	PublicKey    string
	SecretKeySet bool
	Enabled      bool
	Result       *testVM
}

func keyPlaceholder(set bool, empty string) string {
	if set {
		return "Stored encrypted. Type a new key to replace it."
	}
	return empty
}

// maskedSecret stands in for a stored secret the server never returns.
const maskedSecret = "••••••••••••••••"

// --- embedder ---

type sbEmbedderVM struct {
	TypeOpts  []sbOpt
	BaseURL   string
	Model     string
	ModelOrig string
	Dims      string
	DimsOrig  string
	KeySet    bool
	Enabled   bool
	Stored    string
	Waiting   string
	Active    bool
	Status    *testVM
	Dirty     int
	// DeleteStored is the Delete stored embeddings card. WhatNext, when
	// set, takes its place right after a delete.
	DeleteStored sbConfirmVM
	WhatNext     string
	Remove       sbConfirmVM
	Error        string
}

const (
	embedderPath      = "/settings/embedder"
	embedderStoredID  = "sb-stored"
	embedderStoredOff = "/settings/embedder/stored/off"
)

// embedderDeleteStored is the Delete stored embeddings card for a user
// holding `stored` vectors. With none there is nothing to ask about, so the
// action is disabled and ?stored=1 leaves the card closed.
func embedderDeleteStored(open bool, stored int32) sbConfirmVM {
	noun := "stored embeddings"
	if stored == 1 {
		noun = "stored embedding"
	}
	return sbConfirmVM{
		ID: embedderStoredID, Open: open && stored > 0, Disabled: stored <= 0,
		Label: "Delete stored embeddings", LabelDetail: "Clears every stored vector. The messages and this configuration stay.",
		Question: "Delete " + thousands(int64(stored)) + " " + noun + "?",
		Detail:   "Memory search finds nothing until messages are embedded again. The messages themselves are untouched.",
		Verb:     "Delete", OpenHref: embedderPath + "?stored=1", CancelHref: embedderPath, Action: "/settings/embedder/stored/delete", InForm: true,
	}
}

// embedderWhatNextDetail words the card that follows a delete of `cleared`
// vectors under the saved model.
func embedderWhatNextDetail(cleared int, model string) string {
	what := "all " + thousands(int64(cleared)) + " messages"
	if cleared == 1 {
		what = "the 1 message"
	}
	return "Re-embedding sends " + what + " through " + orDefault(model, "the model") + " again, oldest first. Turning it off keeps this configuration and stops embedding."
}

func embedderRemove(open bool) sbConfirmVM {
	return sbConfirmVM{
		ID: "sb-remove", Open: open,
		Label: "Remove configuration", LabelDetail: "Messages already embedded stay searchable. To pause and keep the settings, turn off Use this embedder.",
		Question: "Remove the embedder configuration?", Detail: "Messages already embedded stay searchable. New ones wait until an embedder is configured again.",
		Verb: "Remove", OpenHref: "/settings/embedder?remove=1", CancelHref: "/settings/embedder", Action: "/settings/embedder/delete", InForm: true,
	}
}

func (h *Handler) handleEmbedder(w http.ResponseWriter, r *http.Request) {
	h.renderEmbedder(w, r, nil, nil)
}

// renderEmbedder draws the page with a test's result or a refusal, and
// with what was posted over what is stored when a save was refused.
func (h *Handler) renderEmbedder(w http.ResponseWriter, r *http.Request, result *testVM, posted url.Values) {
	rm := embedderRemove(r.URL.Query().Get("remove") == "1")
	if fragmentFor(r, rm.ID) {
		h.render(w, r, http.StatusOK, sbConfirm(rm))
		return
	}
	var stats *psmithv1.GetEmbedderStatsResponse
	if sr, err := h.embedder.GetEmbedderStats(r.Context(), connect.NewRequest(&psmithv1.GetEmbedderStatsRequest{})); err == nil {
		stats = sr.Msg
	}
	del := embedderDeleteStored(r.URL.Query().Get("stored") == "1", stats.GetEmbeddedCount())
	if fragmentFor(r, del.ID) {
		h.render(w, r, http.StatusOK, sbConfirm(del))
		return
	}
	cfgResp, err := h.embedder.GetEmbedderConfig(r.Context(), connect.NewRequest(&psmithv1.GetEmbedderConfigRequest{}))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	c := cfgResp.Msg.GetConfig()
	vm := sbEmbedderVM{
		BaseURL: c.GetBaseUrl(), Model: c.GetModel(), ModelOrig: c.GetModel(),
		KeySet: c.GetApiKeySet(), Enabled: c.GetEnabled(), Status: result, Remove: rm, DeleteStored: del,
		Stored: thousands(int64(stats.GetEmbeddedCount())), Waiting: thousands(int64(stats.GetUnembeddedCount())), Active: stats.GetWorkerActive(),
	}
	// The question only has two answers while the saved config is on: off,
	// nothing re-embeds and there is nothing to turn off.
	if n, err := strconv.Atoi(r.URL.Query().Get("cleared")); err == nil && n > 0 && c.GetEnabled() {
		vm.WhatNext = embedderWhatNextDetail(n, c.GetModel())
	}
	if c.GetDimensions() > 0 {
		vm.Dims = strconv.Itoa(int(c.GetDimensions()))
	}
	vm.DimsOrig = vm.Dims
	if tr, err := h.embedder.ListEmbedderTypes(r.Context(), connect.NewRequest(&psmithv1.ListEmbedderTypesRequest{})); err == nil {
		for i, t := range tr.Msg.GetTypes() {
			vm.TypeOpts = append(vm.TypeOpts, sbOpt{Value: t, Label: t, Selected: t == c.GetType() || (c.GetType() == "" && i == 0)})
		}
	}
	if posted != nil {
		typ := posted.Get("type")
		vm.Dirty = countChanged(
			[2]string{selectedValue(vm.TypeOpts), typ}, [2]string{vm.BaseURL, posted.Get("base_url")},
			[2]string{vm.Model, posted.Get("model")}, [2]string{vm.Dims, strings.TrimSpace(posted.Get("dimensions"))},
			[2]string{strconv.FormatBool(vm.Enabled), posted.Get("enabled")},
			[2]string{"", posted.Get("api_key")})
		for i := range vm.TypeOpts {
			vm.TypeOpts[i].Selected = vm.TypeOpts[i].Value == typ
		}
		vm.BaseURL, vm.Model, vm.Enabled = posted.Get("base_url"), posted.Get("model"), posted.Get("enabled") == "true"
		vm.Dims = strings.TrimSpace(posted.Get("dimensions"))
	}
	h.answer(w, r, "/settings/embedder", http.StatusOK, embedderScreen(h.loadSnav(r.Context(), r, "embedder"), vm))
}

func (h *Handler) handleEmbedderSave(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	typ := strings.TrimSpace(r.PostFormValue("type"))
	baseURL := strings.TrimSpace(r.PostFormValue("base_url"))
	model := strings.TrimSpace(r.PostFormValue("model"))
	enabled := r.PostFormValue("enabled") == "true"
	req := &psmithv1.UpdateEmbedderConfigRequest{Type: &typ, BaseUrl: &baseURL, Model: &model, Enabled: &enabled}
	// An empty field leaves the stored dimension alone; the RPC checks the range.
	if raw := strings.TrimSpace(r.PostFormValue("dimensions")); raw != "" {
		d, err := strconv.ParseInt(raw, 10, 32)
		if err != nil {
			h.renderEmbedder(w, r, &testVM{Message: "Dimensions has to be a whole number."}, r.PostForm)
			return
		}
		dims := int32(d)
		req.Dimensions = &dims
	}
	if k := r.PostFormValue("api_key"); k != "" {
		req.ApiKey = &k
	}
	if _, err := h.embedder.UpdateEmbedderConfig(r.Context(), connect.NewRequest(req)); err != nil {
		h.renderEmbedder(w, r, &testVM{Message: errMessage(err)}, r.PostForm)
		return
	}
	http.Redirect(w, r, "/settings/embedder", http.StatusSeeOther)
}

func (h *Handler) handleEmbedderTest(w http.ResponseWriter, r *http.Request) {
	resp, err := h.embedder.TestEmbedderConfig(r.Context(), connect.NewRequest(&psmithv1.TestEmbedderConfigRequest{}))
	result := &testVM{}
	switch {
	case err != nil:
		result = testFailed(0, errMessage(err), "The embedder")
	case resp.Msg.GetOk():
		result.OK = true
		result.Message = "Embedded a test phrase in " + strconv.FormatInt(resp.Msg.GetLatencyMs(), 10) + " ms, just now"
	default:
		result = testFailed(resp.Msg.GetLatencyMs(), resp.Msg.GetErrorMessage(), "The embedder")
	}
	h.renderEmbedder(w, r, result, nil)
}

func (h *Handler) handleEmbedderDelete(w http.ResponseWriter, r *http.Request) {
	if _, err := h.embedder.DeleteEmbedderConfig(r.Context(), connect.NewRequest(&psmithv1.DeleteEmbedderConfigRequest{})); err != nil {
		h.renderEmbedder(w, r, &testVM{Message: errMessage(err)}, nil)
		return
	}
	http.Redirect(w, r, "/settings/embedder", http.StatusSeeOther)
}

// handleEmbedderStoredDelete clears the caller's vectors and lands on the
// page with the count in the query, which is what draws the what-next card
// and lets it survive a reload.
func (h *Handler) handleEmbedderStoredDelete(w http.ResponseWriter, r *http.Request) {
	resp, err := h.embedder.DeleteStoredEmbeddings(r.Context(), connect.NewRequest(&psmithv1.DeleteStoredEmbeddingsRequest{}))
	if err != nil {
		h.renderEmbedder(w, r, &testVM{Message: errMessage(err)}, nil)
		return
	}
	to := embedderPath
	if n := resp.Msg.GetClearedCount(); n > 0 {
		to += "?cleared=" + strconv.Itoa(int(n))
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// handleEmbedderStoredOff answers "Turn embedding off". It sends only the
// flag, so the update's sparse merge keeps the saved config and whatever is
// typed in the page's form is dropped. A config that is already off is left
// alone: updating a user with no row would create one from the defaults.
func (h *Handler) handleEmbedderStoredOff(w http.ResponseWriter, r *http.Request) {
	cfg, err := h.embedder.GetEmbedderConfig(r.Context(), connect.NewRequest(&psmithv1.GetEmbedderConfigRequest{}))
	if err != nil {
		h.renderEmbedder(w, r, &testVM{Message: errMessage(err)}, nil)
		return
	}
	if cfg.Msg.GetConfig().GetEnabled() {
		off := false
		if _, err := h.embedder.UpdateEmbedderConfig(r.Context(), connect.NewRequest(&psmithv1.UpdateEmbedderConfigRequest{Enabled: &off})); err != nil {
			h.renderEmbedder(w, r, &testVM{Message: errMessage(err)}, nil)
			return
		}
	}
	http.Redirect(w, r, embedderPath, http.StatusSeeOther)
}

// --- langfuse ---

type sbLangfuseVM struct {
	Host      string
	PublicKey string
	SecretSet bool
	Replace   bool // the secret row shows an input
	Enabled   bool
	// Locked: Send traces can't be turned on until there is a public key
	// and a secret, as on the apps. Script unlocks it once both are typed.
	Locked   bool
	LastEmit string
	Status   *testVM
	Dirty    int
	Remove   sbConfirmVM
}

func langfuseRemove(open bool) sbConfirmVM {
	return sbConfirmVM{
		ID: "sb-remove", Open: open,
		Label: "Remove configuration", LabelDetail: "The keys go and tracing stops. To keep the keys and pause tracing, turn off Send traces instead.",
		Question: "Remove the Langfuse configuration?", Detail: "The keys go and tracing stops. To keep the keys and pause tracing, turn off Send traces instead.",
		Verb: "Remove", OpenHref: "/settings/langfuse?remove=1", CancelHref: "/settings/langfuse", Action: "/settings/langfuse/delete", InForm: true,
	}
}

func (h *Handler) handleLangfuse(w http.ResponseWriter, r *http.Request) {
	h.renderLangfuse(w, r, nil, nil)
}

func (h *Handler) renderLangfuse(w http.ResponseWriter, r *http.Request, result *testVM, posted url.Values) {
	rm := langfuseRemove(r.URL.Query().Get("remove") == "1")
	if fragmentFor(r, rm.ID) {
		h.render(w, r, http.StatusOK, sbConfirm(rm))
		return
	}
	cfgResp, err := h.langfuse.GetLangfuseConfig(r.Context(), connect.NewRequest(&psmithv1.GetLangfuseConfigRequest{}))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	c := cfgResp.Msg.GetConfig()
	vm := sbLangfuseVM{
		Host: c.GetHost(), PublicKey: c.GetPublicKey(), SecretSet: c.GetSecretKeySet(),
		Replace: r.URL.Query().Get("replace") == "1" || !c.GetSecretKeySet(),
		Enabled: c.GetEnabled(), Status: result, Remove: rm, LastEmit: "None since the server started",
	}
	if t := c.GetLastEmittedAt(); t != nil && !t.AsTime().IsZero() {
		vm.LastEmit = agoLabel(time.Now(), t.AsTime().Local())
	}
	if posted != nil {
		vm.Dirty = countChanged(
			[2]string{vm.Host, posted.Get("host")}, [2]string{vm.PublicKey, posted.Get("public_key")},
			[2]string{strconv.FormatBool(vm.Enabled), posted.Get("enabled")}, [2]string{"", posted.Get("secret_key")})
		vm.Host, vm.PublicKey, vm.Enabled = posted.Get("host"), posted.Get("public_key"), posted.Get("enabled") == "true"
	}
	vm.Locked = !vm.Enabled && (strings.TrimSpace(vm.PublicKey) == "" || !vm.SecretSet)
	h.answer(w, r, "/settings/langfuse", http.StatusOK, langfuseScreen(h.loadSnav(r.Context(), r, "langfuse"), vm))
}

func (h *Handler) handleLangfuseSave(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	host := strings.TrimSpace(r.PostFormValue("host"))
	pub := strings.TrimSpace(r.PostFormValue("public_key"))
	enabled := r.PostFormValue("enabled") == "true"
	req := &psmithv1.UpdateLangfuseConfigRequest{Host: &host, PublicKey: &pub, Enabled: &enabled}
	if k := r.PostFormValue("secret_key"); k != "" {
		req.SecretKey = &k
	}
	if _, err := h.langfuse.UpdateLangfuseConfig(r.Context(), connect.NewRequest(req)); err != nil {
		h.renderLangfuse(w, r, &testVM{Message: errMessage(err)}, r.PostForm)
		return
	}
	http.Redirect(w, r, "/settings/langfuse", http.StatusSeeOther)
}

func (h *Handler) handleLangfuseTest(w http.ResponseWriter, r *http.Request) {
	resp, err := h.langfuse.TestLangfuseConfig(r.Context(), connect.NewRequest(&psmithv1.TestLangfuseConfigRequest{}))
	result := &testVM{}
	switch {
	case err != nil:
		result = testFailed(0, errMessage(err), "Langfuse")
	case resp.Msg.GetOk():
		result.OK = true
		result.Message = "Test trace sent in " + strconv.FormatInt(resp.Msg.GetLatencyMs(), 10) + " ms, just now. Look for it in your Langfuse Traces tab."
	default:
		result = testFailed(resp.Msg.GetLatencyMs(), resp.Msg.GetErrorMessage(), "Langfuse")
	}
	h.renderLangfuse(w, r, result, nil)
}

func (h *Handler) handleLangfuseDelete(w http.ResponseWriter, r *http.Request) {
	if _, err := h.langfuse.DeleteLangfuseConfig(r.Context(), connect.NewRequest(&psmithv1.DeleteLangfuseConfigRequest{})); err != nil {
		h.renderLangfuse(w, r, &testVM{Message: errMessage(err)}, nil)
		return
	}
	http.Redirect(w, r, "/settings/langfuse", http.StatusSeeOther)
}

// countChanged counts the pairs whose stored and posted values differ, at
// least one: a refused save always has something unsaved.
func countChanged(pairs ...[2]string) int {
	n := 0
	for _, p := range pairs {
		if strings.TrimSpace(p[0]) != strings.TrimSpace(p[1]) {
			n++
		}
	}
	return max(n, 1)
}
