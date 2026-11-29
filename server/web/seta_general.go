package web

import (
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/costforecast"
)

// --- General ---

// pwFlashCookie carries "Password changed" across the redirect after a
// change, once: a query string would say it again on every reload.
const pwFlashCookie = "psmith_pw_changed"

func (h *Handler) handleGeneral(w http.ResponseWriter, r *http.Request) {
	st := generalState{Warn: r.URL.Query().Get("warn")}
	if c, err := r.Cookie(pwFlashCookie); err == nil && c.Value == "1" {
		st.Pw = &testVM{OK: true, Message: "Password changed just now"}
		http.SetCookie(w, &http.Cookie{Name: pwFlashCookie, Value: "", Path: "/settings/general", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil})
	}
	h.renderGeneral(w, r, http.StatusOK, st)
}

// generalState is what a General render carries beyond the stored values:
// the warning choice and the number typed for Custom, a refused warning,
// and the password form's outcome.
type generalState struct {
	Index      bool
	Warn       string
	WarnCustom string
	WarnError  string
	Pw         *testVM
	// A refused cost warning: the mode it was posted for, what was typed
	// and why it was refused.
	CostMode  string
	CostValue string
	CostError string
}

func (h *Handler) renderGeneral(w http.ResponseWriter, r *http.Request, status int, st generalState) {
	ctx := r.Context()
	g := generalVM{Index: st.Index, Server: r.Host, Version: auth.BuildVersion(), PwResult: st.Pw, WarnSel: "0"}
	if u, ok := auth.FromContext(ctx); ok {
		g.Login, g.UserName, g.Admin = u.Username, u.Username, u.IsAdmin
		if u.DisplayName != nil && *u.DisplayName != "" {
			g.UserName = *u.DisplayName
		}
	}
	if g.UserName != "" {
		g.Initial = strings.ToUpper(g.UserName[:1])
	}
	if h.prefs != nil {
		if resp, err := h.prefs.GetPreferences(ctx, connect.NewRequest(&psmithv1.GetPreferencesRequest{})); err == nil {
			g.WarnSel, g.WarnCustom = saWarnChoice(resp.Msg.GetPreferences().GetContextWarningTokens())
		}
	}
	g.Cost = costGroupOf(h.costSettings(ctx))
	if st.CostError != "" {
		g.Cost.Mode, g.Cost.Value, g.Cost.Error = st.CostMode, st.CostValue, st.CostError
	}
	if st.Warn == "custom" {
		g.WarnSel = "custom"
	}
	if st.WarnError != "" {
		g.WarnCustom, g.WarnError = st.WarnCustom, st.WarnError
	}
	h.render(w, r, status, generalScreen(h.loadSnav(ctx, r, "general"), g))
}

// saWarnChoice maps a stored threshold to the select's option, falling back to
// Custom for values the list doesn't carry.
func saWarnChoice(tokens int32) (sel, custom string) {
	v := strconv.Itoa(int(tokens))
	if slices.ContainsFunc(saWarnOpts, func(o saOpt) bool { return o.Value == v }) {
		return v, ""
	}
	return "custom", saGroupInt(int64(tokens))
}

func (h *Handler) handleWarningSave(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	sel := r.PostFormValue("warn")
	var tokens int32
	if sel == "custom" {
		raw := r.PostFormValue("custom")
		if strings.TrimSpace(raw) == "" {
			// Custom chosen with no number yet: show the field and wait.
			http.Redirect(w, r, "/settings/general?warn=custom", http.StatusSeeOther)
			return
		}
		n, err := saParseInt("The warning", raw)
		if err == nil && *n < 0 {
			err = errors.New("The warning can’t be below zero")
		}
		if err != nil {
			h.renderGeneral(w, r, http.StatusUnprocessableEntity, generalState{Warn: "custom", WarnCustom: raw, WarnError: err.Error()})
			return
		}
		tokens = *n
	} else {
		n, err := strconv.Atoi(sel)
		if err != nil || n < 0 {
			http.Error(w, "bad warning", http.StatusBadRequest)
			return
		}
		tokens = int32(n)
	}
	if _, err := h.prefs.UpdatePreferences(r.Context(), connect.NewRequest(&psmithv1.UpdatePreferencesRequest{ContextWarningTokens: &tokens})); err != nil {
		http.Error(w, saErrMsg(err), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/settings/general", http.StatusSeeOther)
}

// costGroupVM is General's Cost warning group: how the threshold is derived
// and the one value that mode uses.
type costGroupVM struct {
	Mode  string // "share" or "fixed"
	Value string // "10%" or "$0.50", as the field shows it
	Error string
	// Example is what the share comes to on a $5 model ("$0.50"), for the
	// helper text. Empty in fixed mode or while the field holds an error.
	Example string
	Share   string // the share in the helper text: "10%"
}

// costExamplePrice is the input price per million the helper text works its
// example on.
const costExamplePrice = 5.0

func costGroupOf(s costforecast.ThresholdSettings) costGroupVM {
	if s.Mode == costforecast.ModeFixed {
		return costGroupVM{Mode: "fixed", Value: usdAmount(s.FixedUSD)}
	}
	share := saFloat(s.SharePercent) + "%"
	return costGroupVM{Mode: "share", Value: share, Share: share, Example: usdAmount(s.SharePercent / 100 * costExamplePrice)}
}

// parseCostShare reads a share of the input price: "10", "10%", "2.5 %".
// The bounds are the preferences service's: more than 0, at most 1,000.
func parseCostShare(raw string) (float64, error) {
	v := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), "%"))
	n, err := saParseFloat("The share", v)
	if err != nil {
		return 0, err
	}
	if n == nil {
		return 0, errors.New("Enter a share, like 10%")
	}
	if math.IsNaN(*n) || *n <= 0 || *n > costforecast.MaxSharePercent {
		return 0, errors.New("The share must be more than 0% and at most 1,000%")
	}
	return *n, nil
}

// parseCostAmount reads a dollar amount: "0.50", "$0.50", "$ 1,250". It must
// be more than zero, as the preferences and models services require.
func parseCostAmount(raw string) (float64, error) {
	v := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "$"))
	n, err := saParseFloat("The amount", v)
	if err != nil {
		return 0, err
	}
	if n == nil {
		return 0, errors.New("Enter an amount, like $0.50")
	}
	if math.IsNaN(*n) || math.IsInf(*n, 0) || *n <= 0 {
		return 0, errors.New("The amount must be more than $0")
	}
	return *n, nil
}

// handleCostWarningSave stores the cost warning. The mode buttons post the
// mode alone, which switches to that mode's stored value; the value field
// posts its mode with it.
func (h *Handler) handleCostWarningSave(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	req := &psmithv1.UpdatePreferencesRequest{}
	mode := r.PostFormValue("mode")
	switch mode {
	case "share":
		req.CostWarningMode = psmithv1.CostWarningMode_COST_WARNING_MODE_SHARE.Enum()
	case "fixed":
		req.CostWarningMode = psmithv1.CostWarningMode_COST_WARNING_MODE_FIXED.Enum()
	default:
		http.Error(w, "bad cost warning mode", http.StatusBadRequest)
		return
	}
	if _, typed := r.PostForm["value"]; typed {
		raw := r.PostFormValue("value")
		var err error
		var v float64
		if mode == "share" {
			if v, err = parseCostShare(raw); err == nil {
				req.CostWarningSharePercent = &v
			}
		} else if v, err = parseCostAmount(raw); err == nil {
			req.CostWarningFixedUsd = &v
		}
		if err != nil {
			h.renderGeneral(w, r, http.StatusUnprocessableEntity, generalState{CostMode: mode, CostValue: raw, CostError: err.Error()})
			return
		}
	}
	if _, err := h.prefs.UpdatePreferences(r.Context(), connect.NewRequest(req)); err != nil {
		if connect.CodeOf(err) == connect.CodeInvalidArgument {
			h.renderGeneral(w, r, http.StatusUnprocessableEntity, generalState{CostMode: mode, CostValue: r.PostFormValue("value"), CostError: saErrMsg(err)})
			return
		}
		http.Error(w, saErrMsg(err), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/settings/general", http.StatusSeeOther)
}

func (h *Handler) handlePasswordChange(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	cur, nw, conf := r.PostFormValue("current"), r.PostFormValue("new"), r.PostFormValue("confirm")
	fail := func(msg string) {
		h.renderGeneral(w, r, http.StatusUnprocessableEntity, generalState{Pw: &testVM{Message: msg}})
	}
	switch {
	case nw == "":
		fail("Enter a new password")
		return
	case nw != conf:
		fail("The new passwords don’t match")
		return
	}
	if _, err := h.auth.ChangePassword(r.Context(), connect.NewRequest(&psmithv1.ChangePasswordRequest{OldPassword: cur, NewPassword: nw})); err != nil {
		if connect.CodeOf(err) == connect.CodeUnauthenticated {
			fail("The current password is wrong")
			return
		}
		fail(saErrMsg(err))
		return
	}
	http.SetCookie(w, &http.Cookie{Name: pwFlashCookie, Value: "1", Path: "/settings/general", MaxAge: 60, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil})
	http.Redirect(w, r, "/settings/general", http.StatusSeeOther)
}

// --- Appearance ---

// Text size and turn details are per browser, like theme and mode, and live
// in cookies beside them.
const (
	textSizeCookie = "psmith_text"
	turnsCookie    = "psmith_turns"
)

type saDisplayPrefs struct {
	TextSize int  // percent, 80 to 160
	Turns    bool // show turn details on every reply
}

func saReadDisplayPrefs(r *http.Request) saDisplayPrefs {
	p := saDisplayPrefs{TextSize: 100}
	if c, err := r.Cookie(textSizeCookie); err == nil {
		if n, err := strconv.Atoi(c.Value); err == nil && n >= 80 && n <= 160 {
			p.TextSize = n
		}
	}
	if c, err := r.Cookie(turnsCookie); err == nil {
		p.Turns = c.Value == "1"
	}
	return p
}

func (h *Handler) handleAppearancePage(w http.ResponseWriter, r *http.Request) {
	ui, dp := readPrefs(r), saReadDisplayPrefs(r)
	a := appearanceVM{Mode: ui.Mode, TextSize: dp.TextSize, Turns: dp.Turns}
	for _, id := range themeIDs {
		a.Themes = append(a.Themes, themeCardVM{ID: id, Name: themeNames[id], Blurb: saThemeBlurbs[id], On: id == ui.Theme})
	}
	h.render(w, r, http.StatusOK, appearanceScreen(h.loadSnav(r.Context(), r, "appearance"), a))
}

// handleDisplayPrefs stores text size and turn details. Either may be absent
// to leave it alone. Script readers aren't kept out: the client applies the
// text size before first paint from this cookie.
func (h *Handler) handleDisplayPrefs(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	set := func(name, v string) {
		http.SetCookie(w, &http.Cookie{Name: name, Value: v, Path: "/", MaxAge: int((365 * 24 * time.Hour).Seconds()), SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil})
	}
	if v := r.PostFormValue("text_size"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 80 || n > 160 {
			http.Error(w, "text size must be 80 to 160", http.StatusBadRequest)
			return
		}
		set(textSizeCookie, strconv.Itoa(n))
	}
	switch r.PostFormValue("turn_details") {
	case "true":
		set(turnsCookie, "1")
	case "false":
		set(turnsCookie, "0")
	}
	if r.Header.Get("HX-Request") != "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, "/settings/appearance", http.StatusSeeOther)
}
