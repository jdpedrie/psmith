package web

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/providerauth"
)

// Connecting a provider by signing in. The server runs the flow; this file
// starts one, catches the redirect on /auth/callback, and takes the pasted
// address when the redirect can't reach this psmithd. See
// docs/design/provider-sign-in.md, "Who catches the redirect".

// signInPendingTTL outlives a flow's ten minutes so a failure that lands at
// the very end can still be shown on the page it redirects to.
const signInPendingTTL = 15 * time.Minute

// signInPending is what the web client remembers about a sign-in it started,
// keyed by flow id. It never leaves the server: the callback arrives without
// a session and with a query anyone can write, so where to send the browser
// afterwards has to come from here.
type signInPending struct {
	origin       string // scheme://host the user was browsing when it started
	userID       uuid.UUID
	tile         string // the Add provider tile to return to
	providerID   string // set when an existing provider is signing in again
	authorizeURL string
	errMsg       string // why the callback failed, for the page it returns to
	expires      time.Time
}

// back is the page a sign-in returns to when it doesn't end on a provider.
func (p signInPending) back() string {
	if p.providerID != "" {
		return "/settings/providers/" + p.providerID
	}
	return "/settings/providers/new?t=" + url.QueryEscape(p.tile)
}

type signInBook struct {
	mu sync.Mutex
	m  map[string]signInPending
}

func (b *signInBook) put(flowID string, p signInPending) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	if b.m == nil {
		b.m = map[string]signInPending{}
	}
	for id, old := range b.m {
		if now.After(old.expires) {
			delete(b.m, id)
		}
	}
	p.expires = now.Add(signInPendingTTL)
	b.m[flowID] = p
}

func (b *signInBook) get(flowID string) (signInPending, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p, ok := b.m[flowID]
	if !ok || time.Now().After(p.expires) {
		return signInPending{}, false
	}
	return p, true
}

// fail records why a flow's callback failed and reports whether the flow was
// one this client started.
func (b *signInBook) fail(flowID, msg string) (signInPending, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p, ok := b.m[flowID]
	if !ok {
		return signInPending{}, false
	}
	p.errMsg = msg
	b.m[flowID] = p
	return p, true
}

func (b *signInBook) drop(flowID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.m, flowID)
}

// pendingSignIn returns a pending sign-in only to the user who started it.
func (h *Handler) pendingSignIn(r *http.Request, flowID string) (signInPending, bool) {
	if flowID == "" {
		return signInPending{}, false
	}
	p, ok := h.signIns.get(flowID)
	u, authed := auth.FromContext(r.Context())
	if !ok || !authed || p.userID != u.ID {
		return signInPending{}, false
	}
	return p, true
}

// requestOrigin is the address the browser used to reach this server. Behind
// a TLS-terminating proxy the request arrives as plain HTTP, so the proxy's
// X-Forwarded-Proto decides the scheme. Only the scheme is taken from the
// header: the host stays the request's own, so a forged header can at worst
// send the forger's own sign-in back over http.
func requestOrigin(r *http.Request) string {
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return "https://" + r.Host
	}
	return "http://" + r.Host
}

// loopbackPort returns the port when the browser reached this psmithd over
// plain HTTP on a loopback address, which is the only case where a redirect
// to 127.0.0.1 lands back here.
func loopbackPort(r *http.Request) (string, bool) {
	if r.TLS != nil {
		return "", false
	}
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil || port == "" {
		return "", false
	}
	switch strings.ToLower(host) {
	case "127.0.0.1", "localhost", "::1":
		return port, true
	}
	return "", false
}

// signInRedirect picks where the provider sends the browser back. caught is
// false when nothing this psmithd serves can catch it and the user pastes the
// address instead.
func signInRedirect(kind string, r *http.Request) (redirectURI string, caught bool) {
	if kind != providerauth.KindChatGPT {
		return requestOrigin(r) + "/auth/callback", true
	}
	// ChatGPT only redirects to 127.0.0.1, whatever name the user browsed by.
	if port, ok := loopbackPort(r); ok {
		return "http://127.0.0.1:" + port + "/auth/callback", true
	}
	return "", false
}

// signInErrMsg words a sign-in failure for the page.
func signInErrMsg(err error) string {
	if errors.Is(err, providerauth.ErrFlowNotFound) || connect.CodeOf(err) == connect.CodeNotFound {
		return "That sign-in has expired. Start it again."
	}
	if connect.CodeOf(err) == connect.CodeUnimplemented {
		return "Sign-in isn’t set up on this server."
	}
	msg := strings.TrimSpace(saErrMsg(err))
	if r, n := utf8.DecodeRuneInString(msg); n > 0 {
		msg = string(unicode.ToUpper(r)) + msg[n:]
	}
	if msg != "" && !strings.HasSuffix(msg, ".") {
		msg += "."
	}
	return msg
}

// signInCopy is the wording for one sign-in kind.
type signInCopy struct {
	Button string // the label of the button that starts it
	Note   string // the line under the button
}

func signInCopyFor(kind, name string, newTab bool) signInCopy {
	switch kind {
	case providerauth.KindChatGPT:
		c := signInCopy{Button: "Continue with ChatGPT", Note: "Opens chatgpt.com. Psmith never sees your password."}
		if newTab {
			c.Note = "Opens chatgpt.com in a new tab. Psmith never sees your password."
		}
		return c
	case providerauth.KindOpenRouter:
		return signInCopy{Button: "Connect with OpenRouter", Note: "Creates a key in your OpenRouter account and saves it here."}
	}
	return signInCopy{Button: "Sign in with " + name}
}

// pasteVM is the card that takes the address the browser ended on.
type pasteVM struct {
	Flow         string
	Tile         string // Add provider tile it belongs to
	ProviderID   string // or the provider signing in again
	Value        string
	Error        string
	AuthorizeURL string // "" when the flow isn't this user's or has expired
	Cancel       string
}

func (h *Handler) pasteCard(r *http.Request, flowID, tile, providerID string) *pasteVM {
	p := &pasteVM{Flow: flowID, Tile: tile, ProviderID: providerID, Cancel: "/settings/providers/new?t=" + url.QueryEscape(tile)}
	if providerID != "" {
		p.Cancel = "/settings/providers/" + providerID
	}
	if pend, ok := h.pendingSignIn(r, flowID); ok {
		p.AuthorizeURL = pend.authorizeURL
	}
	return p
}

// handleSignInStart starts a sign-in that will add a provider.
func (h *Handler) handleSignInStart(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	sel := r.PostFormValue("t")
	h.startSignIn(w, r, r.PostFormValue("kind"), signInPending{tile: sel}, func(msg string) {
		h.renderAddProviderWith(w, r, http.StatusUnprocessableEntity, sel, nil, msg, nil)
	})
}

// handleSignInAgain starts a sign-in that renews an existing provider.
func (h *Handler) handleSignInAgain(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	id := r.PathValue("id")
	resp, err := h.models.GetUserModelProvider(r.Context(), connect.NewRequest(&psmithv1.GetUserModelProviderRequest{Id: id}))
	if err != nil {
		http.Error(w, "provider not found", http.StatusNotFound)
		return
	}
	fail := func(msg string) {
		h.renderProviderPage(w, r, http.StatusUnprocessableEntity, id, providerPageState{Error: msg})
	}
	si := resp.Msg.GetProvider().GetSignIn()
	if si == nil {
		fail("This provider wasn’t connected by signing in.")
		return
	}
	h.startSignIn(w, r, si.GetKind(), signInPending{providerID: id}, fail)
}

// startSignIn asks the service for a flow and sends the browser to the
// provider. When this psmithd can't catch the redirect it sends the browser
// to the paste card instead; a page with scripting asks with tab=1 and gets
// both addresses back, so it can open the provider in a new tab.
func (h *Handler) startSignIn(w http.ResponseWriter, r *http.Request, kind string, pend signInPending, fail func(string)) {
	wantsJSON := r.PostFormValue("tab") == "1"
	failed := func(msg string) {
		if wantsJSON {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": msg})
			return
		}
		fail(msg)
	}
	if kind == "" {
		failed("Pick a provider that offers sign-in.")
		return
	}
	redirectURI, caught := signInRedirect(kind, r)
	req := &psmithv1.StartProviderSignInRequest{Kind: kind, RedirectUri: redirectURI}
	if pend.providerID != "" {
		req.ProviderId = &pend.providerID
	}
	resp, err := h.models.StartProviderSignIn(r.Context(), connect.NewRequest(req))
	if err != nil {
		failed(signInErrMsg(err))
		return
	}
	u, _ := auth.FromContext(r.Context())
	pend.origin, pend.userID, pend.authorizeURL = requestOrigin(r), u.ID, resp.Msg.GetAuthorizeUrl()
	h.signIns.put(resp.Msg.GetFlowId(), pend)
	if caught {
		http.Redirect(w, r, resp.Msg.GetAuthorizeUrl(), http.StatusSeeOther)
		return
	}
	next := addQuery(pend.back(), "flow", resp.Msg.GetFlowId())
	if wantsJSON {
		writeJSON(w, http.StatusOK, map[string]string{"authorize_url": resp.Msg.GetAuthorizeUrl(), "next": next})
		return
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// addQuery appends one parameter to a path that may already have a query.
func addQuery(path, key, value string) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + key + "=" + url.QueryEscape(value)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// handleAuthCallback is where a provider sends the browser back. It is not
// behind the session check: someone who browses by localhost has no cookie
// on 127.0.0.1, and the state is already an unguessable handle to a flow
// that knows its user. The browser then goes to the address the sign-in was
// started from, which is remembered here and never read from the request.
func (h *Handler) handleAuthCallback(w http.ResponseWriter, r *http.Request) {
	if h.providerAuth == nil || h.models == nil {
		h.render(w, r, http.StatusNotFound, signInExpiredScreen())
		return
	}
	flow, err := h.providerAuth.TakeByState(r.URL.Query().Get("state"))
	if err != nil {
		h.render(w, r, http.StatusGone, signInExpiredScreen())
		return
	}
	pend, known := h.signIns.get(flow.ID)
	row, err := h.models.FinishSignIn(r.Context(), flow, requestOrigin(r)+r.URL.RequestURI())
	if err != nil {
		msg := signInErrMsg(err)
		if pend, ok := h.signIns.fail(flow.ID, msg); ok {
			http.Redirect(w, r, pend.origin+addQuery(pend.back(), "failed", flow.ID), http.StatusSeeOther)
			return
		}
		h.render(w, r, http.StatusUnprocessableEntity, signInFailedScreen(msg))
		return
	}
	h.signIns.drop(flow.ID)
	dest := "/settings/providers/" + row.ID.String()
	if known {
		dest = pend.origin + dest
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

// handleSignInFinish takes the pasted address, or a bare code, for a flow
// whose redirect couldn't reach this psmithd.
func (h *Handler) handleSignInFinish(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	flowID := r.PostFormValue("flow")
	pasted := strings.TrimSpace(r.PostFormValue("callback"))
	card := h.pasteCard(r, flowID, r.PostFormValue("t"), r.PostFormValue("provider"))
	card.Value = pasted
	fail := func(msg string) {
		card.Error = msg
		if card.ProviderID != "" {
			h.renderProviderPage(w, r, http.StatusUnprocessableEntity, card.ProviderID, providerPageState{Paste: card})
			return
		}
		h.renderAddProviderWith(w, r, http.StatusUnprocessableEntity, card.Tile, nil, "", card)
	}
	if pasted == "" {
		fail("Paste the address of the page that didn’t load.")
		return
	}
	resp, err := h.models.CompleteProviderSignIn(r.Context(), connect.NewRequest(&psmithv1.CompleteProviderSignInRequest{
		FlowId: flowID, Callback: pasted,
	}))
	if err != nil {
		// The service takes the flow before it tries, so a failure here
		// has used it up and there is no address left to reopen.
		card.AuthorizeURL = ""
		h.signIns.drop(flowID)
		fail(signInErrMsg(err))
		return
	}
	h.signIns.drop(flowID)
	http.Redirect(w, r, "/settings/providers/"+resp.Msg.GetProvider().GetId(), http.StatusSeeOther)
}
