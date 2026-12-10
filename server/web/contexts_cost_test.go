package web

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/conversations"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/modelmeta/modelmetatest"
	"github.com/jdpedrie/psmith/server/modelproviders"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/stream"
	"github.com/jdpedrie/psmith/server/testutil"
)

func TestCostPage(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	cat := modelmetatest.Offline()
	models := modelproviders.NewService(q, cat, crypto.Nop{}, slog.Default())
	h := New(Deps{Queries: q, Auth: auth.NewService(q), Models: models, Logger: slog.Default()})

	userCtx, _ := seedUserCtx(t, q)
	rec := do(h.handleCost, httptest.NewRequest("GET", "/settings/cost", nil).WithContext(userCtx))
	if rec.Code != http.StatusOK {
		t.Fatalf("cost status=%d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Usage") || !strings.Contains(body, "$0.00") {
		t.Errorf("cost page missing expected content; body:\n%s", body)
	}
}

func TestContextsView(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	cat := modelmetatest.Offline()
	sup := stream.New(q, slog.Default())
	convos := conversations.NewService(q, pool, cat, sup, crypto.Nop{}, nil, slog.Default())
	h := New(Deps{Queries: q, Auth: auth.NewService(q), Conversations: convos, Supervisor: sup, Logger: slog.Default()})

	fx := seedSendable(t, q, "http://unused")
	userCtx := auth.ContextWithUser(context.Background(), auth.User{ID: fx.userID, Username: "u"})

	// The old contexts page now lives in the inspector.
	listReq := httptest.NewRequest("GET", "/c/"+fx.convID.String()+"/contexts", nil).WithContext(userCtx)
	listReq.SetPathValue("id", fx.convID.String())
	listRec := do(h.handleContexts, listReq)
	if listRec.Code != http.StatusSeeOther || listRec.Header().Get("Location") != "/c/"+fx.convID.String()+"?tab=contexts" {
		t.Fatalf("contexts redirect bad; code=%d location=%q", listRec.Code, listRec.Header().Get("Location"))
	}

	// Look up the active context id and render its read-only view.
	getResp, err := convos.GetConversation(userCtx, connect.NewRequest(&psmithv1.GetConversationRequest{Id: fx.convID.String()}))
	if err != nil {
		t.Fatalf("GetConversation: %v", err)
	}
	cid := getResp.Msg.GetActiveContext().GetId()
	viewReq := httptest.NewRequest("GET", "/c/"+fx.convID.String()+"/context/"+cid, nil).WithContext(userCtx)
	viewReq.SetPathValue("id", fx.convID.String())
	viewReq.SetPathValue("cid", cid)
	viewRec := do(h.handleContextView, viewReq)
	// The active context has no read-only page; it is the conversation.
	if viewRec.Code != http.StatusSeeOther {
		t.Errorf("active context view code=%d want 303", viewRec.Code)
	}
}
