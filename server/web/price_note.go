package web

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"connectrpc.com/connect"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
)

// priceNoteVM is one price change the server made to one of the user's
// models (ADR-0023), shown at the top of the list column until dismissed.
type priceNoteVM struct {
	ID    string
	Name  string
	Lines []string
}

// priceNotes loads the caller's open price changes. A failure leaves the
// list without notes and is logged: the conversations still have to show.
func (h *Handler) priceNotes(ctx context.Context) []priceNoteVM {
	if h.models == nil {
		return nil
	}
	resp, err := h.models.ListModelPriceChanges(ctx, connect.NewRequest(&psmithv1.ListModelPriceChangesRequest{}))
	if err != nil {
		h.logger.Warn("price changes not loaded", "error", err)
		return nil
	}
	out := make([]priceNoteVM, 0, len(resp.Msg.GetChanges()))
	for _, c := range resp.Msg.GetChanges() {
		o, n := c.GetOldPricing(), c.GetNewPricing()
		out = append(out, priceNoteVM{
			ID:   c.GetId(),
			Name: c.GetDisplayName(),
			Lines: priceLines(
				[4]*float64{o.InputPerMillionTokens, o.OutputPerMillionTokens, o.CacheReadPerMillionTokens, o.CacheWritePerMillionTokens},
				[4]*float64{n.InputPerMillionTokens, n.OutputPerMillionTokens, n.CacheReadPerMillionTokens, n.CacheWritePerMillionTokens}),
		})
	}
	return out
}

// priceLines words each price that moved, in a fixed order. The apps word it
// the same way (PsmithModelPriceChange.lines in PsmithKit).
func priceLines(before, after [4]*float64) []string {
	var out []string
	for i, name := range []string{"Input", "Output", "Cache read", "Cache write"} {
		a, b := before[i], after[i]
		if (a == nil) == (b == nil) && (a == nil || *a == *b) {
			continue
		}
		out = append(out, fmt.Sprintf("%s %s → %s per 1M tokens", name, priceAmount(a), priceAmount(b)))
	}
	return out
}

// priceAmount shows whole dollars bare, cents to two places, and a sub-cent
// price in full: $0.0375 rounded to cents would read as a different price.
func priceAmount(v *float64) string {
	if v == nil {
		return "none"
	}
	if *v == float64(int64(*v)) {
		return "$" + strconv.FormatInt(int64(*v), 10)
	}
	cents := strconv.FormatFloat(*v, 'f', 2, 64)
	if back, _ := strconv.ParseFloat(cents, 64); back == *v {
		return "$" + cents
	}
	return "$" + strings.TrimRight(strconv.FormatFloat(*v, 'f', 6, 64), "0")
}

// handleDismissPriceChange closes one note. The service checks it is the
// caller's.
func (h *Handler) handleDismissPriceChange(w http.ResponseWriter, r *http.Request) {
	if _, err := h.models.DismissModelPriceChange(r.Context(), connect.NewRequest(&psmithv1.DismissModelPriceChangeRequest{Id: r.PathValue("id")})); err != nil {
		h.actionFailed(w, err)
		return
	}
	// Not afterAction: that treats the conversation an action was about
	// as possibly the open one, and a note is about none.
	dest := backURL(r)
	if r.Header.Get("HX-Request") == "" {
		http.Redirect(w, r, dest, http.StatusSeeOther)
		return
	}
	h.render(w, r, http.StatusOK, listColumn(h.listAt(r.Context(), r, dest)))
}
