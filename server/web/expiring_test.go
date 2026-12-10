package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/pluginapi"
	expiringblocks "github.com/jdpedrie/psmith/plugins/expiring_blocks"
	"github.com/jdpedrie/psmith/server/store"
)

func (f convFixture) attachExpiringBlocks(t *testing.T) {
	t.Helper()
	conv, err := f.q.GetConversationByID(context.Background(), f.fx.convID)
	if err != nil {
		t.Fatalf("GetConversationByID: %v", err)
	}
	if _, err := f.q.InsertProfilePlugin(context.Background(), store.InsertProfilePluginParams{
		ProfileID: conv.ProfileID, Ordinal: 0, PluginName: expiringblocks.Name,
	}); err != nil {
		t.Fatalf("InsertProfilePlugin: %v", err)
	}
}

func TestLiveReplyHTML_NeverShowsATagOrAHiddenBlock(t *testing.T) {
	t.Parallel()
	tagOn := inlineExpiringRules(&psmithv1.Conversation{InlineExpiringTag: &psmithv1.InlineExpiringTag{}})
	full := "Intro.\n\n<expires after=\"2\">\nStatus: day 3.\n</expires>\n\n<expires after=\"1\" hidden>\nSECRET plan\n</expires>\n\nThe door opens."
	for i := 0; i <= len(full); i++ {
		html := liveReplyHTML(full[:i], tagOn)
		for _, leak := range []string{"expires", "SECRET", "after=", "&lt;"} {
			if strings.Contains(html, leak) {
				t.Fatalf("frame %d shows %q: %s", i, leak, html)
			}
		}
	}
	html := liveReplyHTML(full, tagOn)
	for _, want := range []string{"Intro.", "Status: day 3.", "The door opens."} {
		if !strings.Contains(html, want) {
			t.Errorf("finished frame lost %q: %s", want, html)
		}
	}
}

func TestConvPage_SettledReplyShowsExpiringBlocksUnwrapped(t *testing.T) {
	t.Parallel()
	f := newConvFixture(t)
	f.attachExpiringBlocks(t)
	u := f.msg(t, "", "user", "what now?")
	f.msg(t, u, "assistant", "<expires after=\"2\">\nStatus: day 3.\n</expires>\n\n<expires after=\"2\" hidden>\nSECRET plan\n</expires>\n\nThe door opens.")

	rec := do(f.h.handleConversation, f.req("GET", "/c/"+f.convID, nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	for _, leak := range []string{"SECRET", "&lt;expires", "after=&#34;2"} {
		if strings.Contains(body, leak) {
			t.Errorf("page shows %q", leak)
		}
	}
	for _, want := range []string{"Status: day 3.", "The door opens."} {
		if !strings.Contains(body, want) {
			t.Errorf("page lost %q", want)
		}
	}
}

// The conversation's flag decides the rule the stream handler renders with.
func TestInlineExpiringRules_FollowTheConversation(t *testing.T) {
	t.Parallel()
	if got := inlineExpiringRules(&psmithv1.Conversation{}); got != nil {
		t.Errorf("tag off: got %+v", got)
	}
	if got := inlineExpiringRules(nil); got != nil {
		t.Errorf("no conversation: got %+v", got)
	}
	after := int32(2)
	got := inlineExpiringRules(&psmithv1.Conversation{InlineExpiringTag: &psmithv1.InlineExpiringTag{DefaultAfter: &after, HiddenByDefault: true}})
	if len(got) != 1 || got[0] != (pluginapi.ExpiringRule{Inline: true, After: 2, Hidden: true}) {
		t.Errorf("defaults: got %+v", got)
	}
	bare := inlineExpiringRules(&psmithv1.Conversation{InlineExpiringTag: &psmithv1.InlineExpiringTag{}})
	if len(bare) != 1 || bare[0] != (pluginapi.ExpiringRule{Inline: true, After: -1}) {
		t.Errorf("no defaults: got %+v", bare)
	}
}

// With the plugin off the tag is the user's text, streaming and settled.
func TestExpiresTag_ShowsAsTypedWhenThePluginIsOff(t *testing.T) {
	t.Parallel()
	if html := liveReplyHTML("A <expires aft", nil); !strings.Contains(html, "&lt;expires aft") {
		t.Errorf("a half-typed tag was held back: %s", html)
	}
	if html := liveReplyHTML("<expires after=\"1\" hidden>SECRET</expires>", nil); !strings.Contains(html, "SECRET") {
		t.Errorf("streaming hid a block with the plugin off: %s", html)
	}

	f := newConvFixture(t)
	u := f.msg(t, "", "user", "what now?")
	f.msg(t, u, "assistant", "<expires after=\"2\" hidden>\nSECRET plan\n</expires>\n\nThe door opens.")
	rec := do(f.h.handleConversation, f.req("GET", "/c/"+f.convID, nil))
	if body := rec.Body.String(); !strings.Contains(body, "SECRET plan") {
		t.Error("the settled page hid a block with the plugin off")
	}
}
