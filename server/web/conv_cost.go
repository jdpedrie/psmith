package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/conversations"
	"github.com/jdpedrie/psmith/server/costforecast"
)

// costLabelVM is the composer's cost label: what it says now, and what it
// turns into when the provider's cache runs out with the page sitting idle.
type costLabelVM struct {
	// Refresh is the URL the label reloads itself from. Empty means the
	// composer draws no label at all (drafts, fixtures without one).
	Refresh string
	// Show is false when nothing warns right now.
	Show bool
	Now  costTextVM
	// ExpiresMs is when Cold replaces Now, in Unix milliseconds; 0 when
	// the answer never changes. Cold with an empty Full means the label
	// goes away at that moment.
	ExpiresMs int64
	Cold      costTextVM
}

// costTextVM is one wording of the label.
type costTextVM struct {
	Full  string // "Cache expired · about $0.94"
	Short string // "about $0.94", all a phone has room for
	Title string // the arithmetic, as the full form's tooltip
	Aria  string // "Cache expired, about $0.94 to send"
}

// unlessLive empties the label while a reply streams: the forecast is about
// the next message, and there is none to send until this one ends. The
// element stays so the refresh after the reply has somewhere to land.
func (l costLabelVM) unlessLive(live bool) costLabelVM {
	if live {
		return costLabelVM{Refresh: l.Refresh}
	}
	return l
}

// costLabelFrom decides the label for a forecast at a moment. The decision,
// the wording and the tooltip's arithmetic are costforecast's, which mirrors
// PsmithKit so the apps say the same.
func costLabelFrom(f costforecast.Forecast, now time.Time) costLabelVM {
	var l costLabelVM
	if !f.Available {
		return l
	}
	if w, ok := f.WarningAt(now); ok {
		l.Show, l.Now = true, costText(f, w, now)
	}
	if at, ok := f.NextChange(now); ok {
		l.ExpiresMs = at.UnixMilli()
		if w, ok := f.WarningAt(at); ok {
			l.Cold = costText(f, w, at)
		}
	}
	return l
}

func costText(f costforecast.Forecast, w costforecast.Warning, at time.Time) costTextVM {
	return costTextVM{Full: w.Label(), Short: w.ShortLabel(), Title: f.Arithmetic(at), Aria: w.AccessibilityLabel()}
}

// usdAmount writes a price or a threshold the way the tooltip does.
func usdAmount(v float64) string { return costforecast.FormatDollars(v) }

// rendersComposer reports whether a request draws the composer. The
// transcript, header and row partials load the conversation many times per
// reply and never show the label, so they skip the forecast.
func rendersComposer(r *http.Request) bool {
	p := r.URL.Path
	return !strings.HasSuffix(p, "/partials/messages") && !strings.HasSuffix(p, "/partials/inspector") &&
		!strings.HasSuffix(p, "/head") && !strings.Contains(p, "/message/")
}

// forecast predicts the next message's input cost for the model the
// composer would send to ("providerID|modelID"; "" resolves the way a send
// without a choice does). Anything that goes wrong reads as "no forecast".
func (h *Handler) forecast(ctx context.Context, convID, modelValue string) costforecast.Forecast {
	u, ok := auth.FromContext(ctx)
	if !ok || h.convos == nil {
		return costforecast.Forecast{}
	}
	cid, err := uuid.Parse(convID)
	if err != nil {
		return costforecast.Forecast{}
	}
	var target *conversations.ForecastTarget
	if pid, mid, ok := splitModelValue(modelValue); ok {
		if p, err := uuid.Parse(pid); err == nil {
			target = &conversations.ForecastTarget{ProviderID: p, ModelID: mid}
		}
	}
	f, err := h.convos.ForecastCost(ctx, u.ID, cid, target)
	if err != nil {
		return costforecast.Forecast{}
	}
	return f
}

// costLabel is the composer's label for a conversation and the model its
// composer shows.
func (h *Handler) costLabel(ctx context.Context, convID, modelValue string) costLabelVM {
	l := costLabelFrom(h.forecast(ctx, convID, modelValue), time.Now())
	l.Refresh = "/c/" + convID + "/partials/cost"
	if modelValue != "" {
		l.Refresh += "?model=" + url.QueryEscape(modelValue)
	}
	return l
}

// handleCostPartial redraws the composer's cost label. conv.js asks for it
// when the transcript changes: a reply ended, a message was edited or
// deleted. It answers the same whether or not a reply is streaming: the
// composer's live state hides the label (conv.css), and deciding it here as
// well would leave the label empty if this request raced the run's end.
func (h *Handler) handleCostPartial(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := h.convos.GetConversation(r.Context(), connect.NewRequest(&psmithv1.GetConversationRequest{Id: id})); err != nil {
		http.Error(w, "conversation not found", http.StatusNotFound)
		return
	}
	l := h.costLabel(r.Context(), id, r.URL.Query().Get("model"))
	h.render(w, r, http.StatusOK, costLabel(l))
}

// --- thresholds, for the settings pages and the inspector ---

// costSettings reads the caller's cost warning preferences as the forecast
// package takes them. No preferences service, or a failed read, gives the
// defaults a new account has.
func (h *Handler) costSettings(ctx context.Context) costforecast.ThresholdSettings {
	s := costforecast.DefaultThresholdSettings()
	if h.prefs == nil {
		return s
	}
	resp, err := h.prefs.GetPreferences(ctx, connect.NewRequest(&psmithv1.GetPreferencesRequest{}))
	if err != nil {
		return s
	}
	return costSettingsOf(resp.Msg.GetPreferences())
}

func costSettingsOf(p *psmithv1.UserPreferences) costforecast.ThresholdSettings {
	s := costforecast.ThresholdSettings{Mode: costforecast.ModeShare, SharePercent: p.GetCostWarningSharePercent(), FixedUSD: p.GetCostWarningFixedUsd()}
	if p.GetCostWarningMode() == psmithv1.CostWarningMode_COST_WARNING_MODE_FIXED {
		s.Mode = costforecast.ModeFixed
	}
	return s
}

// costSourceText says where a threshold comes from, after its figure:
// "10% of input price", "fixed amount", "set for this model".
func costSourceText(t costforecast.Threshold) string {
	switch t.Source {
	case costforecast.SourceModel:
		return "set for this model"
	case costforecast.SourceGlobalFixed:
		return "fixed amount"
	case costforecast.SourceGlobalShare:
		return saFloat(t.SharePercent) + "% of input price"
	}
	return ""
}
