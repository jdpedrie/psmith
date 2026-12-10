package conversations

import (
	"context"
	"testing"

	"connectrpc.com/connect"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	letteredchoices "github.com/jdpedrie/psmith/plugins/lettered_choices"
)

// Database faults are injected into a test's private database rather than
// mocked: hiding a table makes every statement against it fail, and a
// row-level trigger makes writes fail while reads keep working. Either way
// the handler sees a real driver error at a real point in its flow.

func (w covWorld) hideTable(t *testing.T, table string) {
	t.Helper()
	if _, err := w.pool.Exec(context.Background(), `ALTER TABLE `+table+` RENAME TO `+table+`_cov_hidden`); err != nil {
		t.Fatalf("hide %s: %v", table, err)
	}
}

func (w covWorld) failWrites(t *testing.T, table string) {
	t.Helper()
	bg := context.Background()
	if _, err := w.pool.Exec(bg, `CREATE OR REPLACE FUNCTION cov_refuse_write() RETURNS trigger AS $$
		BEGIN RAISE EXCEPTION 'cov: injected write fault'; END $$ LANGUAGE plpgsql`); err != nil {
		t.Fatalf("create fault function: %v", err)
	}
	if _, err := w.pool.Exec(bg, `CREATE TRIGGER cov_refuse_write BEFORE INSERT OR UPDATE OR DELETE ON `+table+
		` FOR EACH ROW EXECUTE FUNCTION cov_refuse_write()`); err != nil {
		t.Fatalf("create fault trigger on %s: %v", table, err)
	}
}

// covCalls is every RPC the fault table can name: the mutations plus reads
// and the variants that take a different path through a handler.
func covCalls() map[string]func(w covWorld) error {
	out := map[string]func(w covWorld) error{}
	for _, m := range covMutations() {
		out[m.name] = m.call
	}
	req := connect.NewRequest[psmithv1.ListMessagesRequest]
	out["GetConversation"] = func(w covWorld) error {
		_, err := w.svc.GetConversation(w.ctx, connect.NewRequest(&psmithv1.GetConversationRequest{Id: w.f.conv.ID.String()}))
		return err
	}
	out["ListConversations"] = func(w covWorld) error {
		_, err := w.svc.ListConversations(w.ctx, connect.NewRequest(&psmithv1.ListConversationsRequest{}))
		return err
	}
	out["CreateConversation"] = func(w covWorld) error {
		_, err := w.svc.CreateConversation(w.ctx, connect.NewRequest(&psmithv1.CreateConversationRequest{ProfileId: w.f.profile.ID.String()}))
		return err
	}
	out["DeleteConversation"] = func(w covWorld) error {
		_, err := w.svc.DeleteConversation(w.ctx, connect.NewRequest(&psmithv1.DeleteConversationRequest{Id: w.f.conv.ID.String()}))
		return err
	}
	out["UnarchiveConversation"] = func(w covWorld) error {
		_, err := w.svc.UnarchiveConversation(w.ctx, connect.NewRequest(&psmithv1.UnarchiveConversationRequest{Id: w.f.conv.ID.String()}))
		return err
	}
	out["UpdateConversation(settings)"] = func(w covWorld) error {
		on := true
		_, err := w.svc.UpdateConversation(w.ctx, connect.NewRequest(&psmithv1.UpdateConversationRequest{
			Id: w.f.conv.ID.String(), Settings: &psmithv1.ConversationSettings{IncludeThinkingInHistory: &on},
		}))
		return err
	}
	out["GenerateConversationTitle"] = func(w covWorld) error {
		_, err := w.svc.GenerateConversationTitle(w.ctx, connect.NewRequest(&psmithv1.GenerateConversationTitleRequest{Id: w.f.conv.ID.String()}))
		return err
	}
	out["GetConversationPlugins"] = func(w covWorld) error {
		_, err := w.svc.GetConversationPlugins(w.ctx, connect.NewRequest(&psmithv1.GetConversationPluginsRequest{ConversationId: w.f.conv.ID.String()}))
		return err
	}
	out["SetConversationPlugins(one)"] = func(w covWorld) error {
		_, err := w.svc.SetConversationPlugins(w.ctx, connect.NewRequest(&psmithv1.SetConversationPluginsRequest{
			ConversationId: w.f.conv.ID.String(),
			Plugins:        []*psmithv1.ConversationPlugin{{PluginName: letteredchoices.Name, Config: []byte(`{"keep_last_n":2}`)}},
		}))
		return err
	}
	out["ResolveConversationPipeline"] = func(w covWorld) error {
		_, err := w.svc.ResolveConversationPipeline(w.ctx, connect.NewRequest(&psmithv1.ResolveConversationPipelineRequest{ConversationId: w.f.conv.ID.String()}))
		return err
	}
	out["ListContexts"] = func(w covWorld) error {
		_, err := w.svc.ListContexts(w.ctx, connect.NewRequest(&psmithv1.ListContextsRequest{ConversationId: w.f.conv.ID.String()}))
		return err
	}
	out["ListMessages"] = func(w covWorld) error {
		_, err := w.svc.ListMessages(w.ctx, req(&psmithv1.ListMessagesRequest{ContextId: w.f.contextID.String()}))
		return err
	}
	out["ListMessages(leaf)"] = func(w covWorld) error {
		leaf := w.userMsg.ID.String()
		_, err := w.svc.ListMessages(w.ctx, req(&psmithv1.ListMessagesRequest{ContextId: w.f.contextID.String(), LeafMessageId: &leaf}))
		return err
	}
	out["ListMessages(full tree)"] = func(w covWorld) error {
		_, err := w.svc.ListMessages(w.ctx, req(&psmithv1.ListMessagesRequest{ContextId: w.f.contextID.String(), FullTree: true}))
		return err
	}
	out["ListMessages(structure)"] = func(w covWorld) error {
		_, err := w.svc.ListMessages(w.ctx, req(&psmithv1.ListMessagesRequest{ContextId: w.f.contextID.String(), FullTree: true, StructureOnly: true}))
		return err
	}
	out["ListMessages(untracked leaf)"] = func(w covWorld) error {
		_, err := w.svc.ListMessages(w.ctx, req(&psmithv1.ListMessagesRequest{ContextId: w.oldCtx.ID.String()}))
		return err
	}
	out["GetMessage"] = func(w covWorld) error {
		_, err := w.svc.GetMessage(w.ctx, connect.NewRequest(&psmithv1.GetMessageRequest{Id: w.userMsg.ID.String()}))
		return err
	}
	out["CountContextTokens"] = func(w covWorld) error {
		_, err := w.svc.CountContextTokens(w.ctx, connect.NewRequest(&psmithv1.CountContextTokensRequest{
			ContextId: w.f.contextID.String(), ProviderId: w.f.provider.ID.String(), ModelId: w.f.modelID,
		}))
		return err
	}
	out["SendMessage(regenerate)"] = func(w covWorld) error {
		pid, mid, parent := w.f.provider.ID.String(), w.f.modelID, w.userMsg.ID.String()
		_, err := w.svc.SendMessage(w.ctx, connect.NewRequest(&psmithv1.SendMessageRequest{
			ConversationId: w.f.conv.ID.String(), Regenerate: true, ParentMessageId: &parent, ProviderId: &pid, ModelId: &mid,
		}))
		return err
	}
	return out
}

func TestDatabaseFaults_SurfaceAsInternal(t *testing.T) {
	t.Parallel()

	guarded := func() []string {
		var names []string
		for _, m := range covMutations() {
			if m.refusesStreaming {
				names = append(names, m.name)
			}
		}
		return names
	}
	all := func() []string {
		var names []string
		for _, m := range covMutations() {
			names = append(names, m.name)
		}
		return names
	}

	faults := []struct {
		name   string
		inject func(t *testing.T, w covWorld)
		calls  []string
	}{
		{
			name:   "active-stream check unavailable",
			inject: func(t *testing.T, w covWorld) { w.hideTable(t, "stream_runs") },
			calls:  append(guarded(), "DeleteConversation"),
		},
		{
			name:   "conversations unreadable",
			inject: func(t *testing.T, w covWorld) { w.hideTable(t, "conversations") },
			calls: append(all(), "GetConversation", "ListConversations", "CreateConversation", "DeleteConversation",
				"UnarchiveConversation", "GenerateConversationTitle", "GetConversationPlugins", "ResolveConversationPipeline",
				"ListContexts", "ListMessages", "GetMessage", "CountContextTokens"),
		},
		{
			name:   "contexts unreadable",
			inject: func(t *testing.T, w covWorld) { w.hideTable(t, "contexts") },
			calls: []string{"ActivateContext", "SetCurrentLeaf", "UpdateContext", "DeleteContext", "EditMessage",
				"DeleteMessage(stitch)", "PromoteCompactionToNewContext", "ListMessages", "GetMessage", "CountContextTokens",
				"GetConversation", "UpdateConversation", "ListContexts", "CreateContextManual", "SendMessage",
				"GenerateConversationTitle", "CreateConversation"},
		},
		{
			name:   "messages unreadable",
			inject: func(t *testing.T, w covWorld) { w.hideTable(t, "messages") },
			calls: []string{"GetMessage", "EditMessage", "DeleteMessage(cascade)", "PromoteCompactionToNewContext", "SetCurrentLeaf",
				"ListMessages", "ListMessages(leaf)", "ListMessages(full tree)", "ListMessages(structure)", "ListMessages(untracked leaf)",
				"SendMessage", "Compact", "CreateConversation", "CreateContextManual"},
		},
		{
			name:   "profiles unreadable",
			inject: func(t *testing.T, w covWorld) { w.hideTable(t, "profiles") },
			calls: []string{"CreateConversation", "SendMessage", "ListMessages", "GetMessage", "PromoteCompactionToNewContext",
				"CreateContextManual", "Compact", "GenerateConversationTitle", "ResolveConversationPipeline"},
		},
		{
			name:   "profile plugins unreadable",
			inject: func(t *testing.T, w covWorld) { w.hideTable(t, "profile_plugins") },
			calls:  []string{"CreateConversation", "SendMessage", "ListMessages", "GetMessage", "ResolveConversationPipeline"},
		},
		{
			name:   "conversation plugins unreadable",
			inject: func(t *testing.T, w covWorld) { w.hideTable(t, "conversation_plugins") },
			calls:  []string{"GetConversationPlugins", "ResolveConversationPipeline", "SetConversationPlugins", "SendMessage", "ListMessages", "GetMessage"},
		},
		{
			name:   "providers unreadable",
			inject: func(t *testing.T, w covWorld) { w.hideTable(t, "user_model_providers") },
			calls:  []string{"SendMessage"},
		},
		{
			name:   "models unreadable",
			inject: func(t *testing.T, w covWorld) { w.hideTable(t, "user_models") },
			calls:  []string{"SendMessage"},
		},
		{
			name:   "attachments unreadable",
			inject: func(t *testing.T, w covWorld) { w.hideTable(t, "message_attachments") },
			calls:  []string{"ListMessages", "ListMessages(full tree)"},
		},
		{
			name: "global plugin settings unreadable",
			inject: func(t *testing.T, w covWorld) {
				insertProfilePlugin(t, w.q, w.f.profile.ID, 0, letteredchoices.Name, `{}`, false)
				w.hideTable(t, "user_plugin_settings")
			},
			calls: []string{"SendMessage", "ListMessages", "GetMessage", "CreateConversation"},
		},
		{
			name:   "message writes fail",
			inject: func(t *testing.T, w covWorld) { w.failWrites(t, "messages") },
			calls: []string{"EditMessage", "DeleteMessage(cascade)", "DeleteMessage(stitch)", "PromoteCompactionToNewContext",
				"CreateContextManual", "CreateConversation", "SendMessage"},
		},
		{
			name:   "context writes fail",
			inject: func(t *testing.T, w covWorld) { w.failWrites(t, "contexts") },
			calls: []string{"ActivateContext", "SetCurrentLeaf", "UpdateContext", "DeleteContext", "PromoteCompactionToNewContext",
				"CreateContextManual", "CreateConversation", "SendMessage", "SendMessage(regenerate)"},
		},
		{
			name:   "conversation writes fail",
			inject: func(t *testing.T, w covWorld) { w.failWrites(t, "conversations") },
			calls: []string{"UpdateConversation", "UpdateConversation(settings)", "DeleteConversation", "ArchiveConversation",
				"UnarchiveConversation", "PinConversation", "UnpinConversation", "CreateConversation"},
		},
		{
			name:   "conversation plugin writes fail",
			inject: func(t *testing.T, w covWorld) { w.failWrites(t, "conversation_plugins") },
			calls:  []string{"SetConversationPlugins(one)"},
		},
		{
			name:   "stream run writes fail",
			inject: func(t *testing.T, w covWorld) { w.failWrites(t, "stream_runs") },
			calls:  []string{"SendMessage", "Compact"},
		},
	}

	calls := covCalls()
	for _, fault := range faults {
		t.Run(fault.name, func(t *testing.T) {
			t.Parallel()
			w := newCovWorld(t)
			fault.inject(t, w)
			for _, name := range fault.calls {
				call, ok := calls[name]
				if !ok {
					t.Fatalf("no call named %q", name)
				}
				if err := call(w); connect.CodeOf(err) != connect.CodeInternal {
					t.Errorf("%s: err = %v, want Internal", name, err)
				}
			}
		})
	}
}
