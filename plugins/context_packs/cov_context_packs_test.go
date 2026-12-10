package contextpacks

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/jdpedrie/psmith/pluginapi"
)

func TestConfig_RejectsMalformedJSONAndNamelessPack(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ cfg, wantErr string }{
		"malformed": {`{"packs":`, "parse config"},
		"no name":   {`{"packs":[{"id":"a","name":"  ","body":"x"}]}`, `pack "a" has no name`},
	}
	for name, tc := range cases {
		if _, err := newContextPacks(json.RawMessage(tc.cfg)); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: err = %v, want containing %q", name, err, tc.wantErr)
		}
	}
}

func TestSystemPrompt_NothingIsPrepended(t *testing.T) {
	t.Parallel()
	if got := build(t, twoPacks).PrependSystemMessage(); got != "" {
		t.Errorf("PrependSystemMessage = %q", got)
	}
}

// A pack armed and then deleted from config is dropped, and the packs still
// in config deliver as normal.
func TestEnvelope_DropsArmedPackRemovedFromConfig(t *testing.T) {
	t.Parallel()
	p := build(t, twoPacks)
	s := newStubStore()
	s.convState = json.RawMessage(`{"armed":["deleted","schema"]}`)

	header, trailer := p.OutgoingMessageEnvelope(ctxWith(s), nil)
	if header != "<context_pack name=\"Schema notes\">\nSCHEMA BODY\n</context_pack>" || trailer != "" {
		t.Errorf("header = %q, trailer = %q", header, trailer)
	}
	raw, _, ok := p.PendingPluginState()
	if !ok {
		t.Fatal("delivery left nothing to bind")
	}
	var l ledger
	if err := json.Unmarshal(raw, &l); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(l.Delivered, []string{"schema"}) {
		t.Errorf("ledger = %v, want only the pack that was sent", l.Delivered)
	}
	if q := s.queue(t); len(q.Armed) != 0 {
		t.Errorf("queue not cleared after delivery: %v", q.Armed)
	}
}

// Unreadable stored state reads as "nothing delivered, nothing armed" rather
// than wedging the plugin.
func TestCorruptStoredStateReadsAsEmpty(t *testing.T) {
	t.Parallel()
	p := build(t, twoPacks)

	s := newStubStore()
	s.state = json.RawMessage(`{{{`)
	s.convState = json.RawMessage(`{"armed":["runbook"]}`)
	if header, _ := p.OutgoingMessageEnvelope(ctxWith(s), nil); !strings.Contains(header, "RUNBOOK BODY") {
		t.Errorf("corrupt ledger blocked delivery: %q", header)
	}

	p = build(t, twoPacks)
	s = newStubStore()
	s.convState = json.RawMessage(`not json`)
	if header, _ := p.OutgoingMessageEnvelope(ctxWith(s), nil); header != "" {
		t.Errorf("corrupt queue delivered something: %q", header)
	}
	if _, _, ok := p.PendingPluginState(); ok {
		t.Error("nothing was delivered, so the ledger must not be rebound")
	}
}

func TestPanel_UndeliveredPackOffersArm(t *testing.T) {
	t.Parallel()
	p := build(t, twoPacks)
	// No store on the context: every pack reads as undelivered and unarmed.
	parts, err := p.RenderPanel(t.Context())
	if err != nil || len(parts) != 1 || parts[0].Fragment == nil {
		t.Fatalf("parts = %+v, err = %v", parts, err)
	}
	var props struct {
		Items []pluginapi.Card `json:"items"`
	}
	if err := json.Unmarshal(parts[0].Fragment.Props, &props); err != nil {
		t.Fatal(err)
	}
	want := []pluginapi.Card{
		{Title: "Deploy runbook", Description: "Release steps", Action: "plugin:arm?id=runbook"},
		{Title: "Schema notes", Description: "Table layout", Action: "plugin:arm?id=schema"},
	}
	if !reflect.DeepEqual(props.Items, want) {
		t.Errorf("cards = %+v\nwant    %+v", props.Items, want)
	}
}

func TestAction_NeedsAStateStore(t *testing.T) {
	t.Parallel()
	err := build(t, twoPacks).HandleAction(t.Context(), "arm", map[string]string{"id": "runbook"})
	if err == nil || !strings.Contains(err.Error(), "no state store") {
		t.Fatalf("err = %v", err)
	}
}

func TestAction_DisarmLeavesOtherPacksArmed(t *testing.T) {
	t.Parallel()
	p := build(t, twoPacks)
	s := newStubStore()
	ctx := ctxWith(s)
	// Armed out of order: the stored queue is kept sorted.
	for _, id := range []string{"schema", "runbook"} {
		if err := p.HandleAction(ctx, "arm", map[string]string{"id": id}); err != nil {
			t.Fatalf("arm %s: %v", id, err)
		}
	}
	if got := s.queue(t).Armed; !reflect.DeepEqual(got, []string{"runbook", "schema"}) {
		t.Fatalf("armed = %v", got)
	}
	if err := p.HandleAction(ctx, "disarm", map[string]string{"id": "runbook"}); err != nil {
		t.Fatalf("disarm: %v", err)
	}
	if got := s.queue(t).Armed; !reflect.DeepEqual(got, []string{"schema"}) {
		t.Errorf("armed after disarm = %v, want [schema]", got)
	}
}

func TestAction_ArmingADeliveredPackIsANoOp(t *testing.T) {
	t.Parallel()
	p := build(t, twoPacks)
	s := newStubStore()
	s.state = json.RawMessage(`{"delivered":["runbook"]}`)
	if err := p.HandleAction(ctxWith(s), "arm", map[string]string{"id": "runbook"}); err != nil {
		t.Fatalf("arm: %v", err)
	}
	if got := s.queue(t).Armed; len(got) != 0 {
		t.Errorf("a delivered pack was queued again: %v", got)
	}
}
