package elicit

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

type stubClient struct {
	resp Response
	err  error
	got  Request
}

func (s *stubClient) Elicit(_ context.Context, req Request) (Response, error) {
	s.got = req
	return s.resp, s.err
}

func TestFromContext_AbsentOnBareContext(t *testing.T) {
	t.Parallel()
	c, ok := FromContext(context.Background())
	if ok || c != nil {
		t.Errorf("bare context returned (%v, %v); wire transports must see no client", c, ok)
	}
}

func TestWithClient_RoundTripsAndSurvivesDerivation(t *testing.T) {
	t.Parallel()
	stub := &stubClient{resp: Response{Action: ActionAccept, Content: json.RawMessage(`{"k":"v"}`)}}
	ctx := WithClient(context.Background(), stub)
	derived, cancel := context.WithCancel(WithOrigin(ctx, Origin{Source: "GitHub", Tool: "create_issue"}))
	defer cancel()

	c, ok := FromContext(derived)
	if !ok {
		t.Fatal("client lost on a derived context")
	}
	resp, err := c.Elicit(derived, Request{Message: "Token?"})
	if err != nil || resp.Action != ActionAccept || string(resp.Content) != `{"k":"v"}` {
		t.Errorf("Elicit through the context = (%+v, %v)", resp, err)
	}
	if stub.got.Message != "Token?" {
		t.Errorf("request did not reach the attached client: %+v", stub.got)
	}
}

func TestWithClient_InnerAttachmentWins(t *testing.T) {
	t.Parallel()
	outer := &stubClient{err: errors.New("outer")}
	inner := &stubClient{err: errors.New("inner")}
	ctx := WithClient(WithClient(context.Background(), outer), inner)
	c, _ := FromContext(ctx)
	if _, err := c.Elicit(ctx, Request{}); err == nil || err.Error() != "inner" {
		t.Errorf("got %v, want the innermost client", err)
	}
}

func TestOrigin_RoundTripAndZeroValue(t *testing.T) {
	t.Parallel()
	if got := OriginFrom(context.Background()); got != (Origin{}) {
		t.Errorf("bare context origin = %+v, want zero", got)
	}
	ctx := WithOrigin(context.Background(), Origin{Source: "Psmith", Tool: "create_user_model_provider"})
	if got := OriginFrom(ctx); got.Source != "Psmith" || got.Tool != "create_user_model_provider" {
		t.Errorf("origin = %+v", got)
	}
	// Origin and client use separate keys: attaching one must not shadow the other.
	ctx = WithClient(ctx, &stubClient{})
	if got := OriginFrom(ctx); got.Tool != "create_user_model_provider" {
		t.Errorf("origin lost after attaching a client: %+v", got)
	}
	if _, ok := FromContext(ctx); !ok {
		t.Error("client lost alongside an origin")
	}
}

// The JSON shapes are the MCP elicitation wire format; clients match on these
// exact keys and action strings.
func TestWireShapes(t *testing.T) {
	t.Parallel()
	req, err := json.Marshal(Request{Message: "API key", RequestedSchema: json.RawMessage(`{"type":"object"}`)})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	if string(req) != `{"message":"API key","requestedSchema":{"type":"object"}}` {
		t.Errorf("request JSON = %s", req)
	}

	for wire, want := range map[string]Action{"accept": ActionAccept, "decline": ActionDecline, "cancel": ActionCancel} {
		var resp Response
		if err := json.Unmarshal([]byte(`{"action":"`+wire+`","content":{"a":1}}`), &resp); err != nil {
			t.Fatalf("unmarshal %s: %v", wire, err)
		}
		if resp.Action != want || string(resp.Content) != `{"a":1}` {
			t.Errorf("%s decoded to %+v", wire, resp)
		}
	}

	declined, err := json.Marshal(Response{Action: ActionDecline})
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	if string(declined) != `{"action":"decline"}` {
		t.Errorf("a response without content must omit the key, got %s", declined)
	}
}
