package host

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

type covCompleter struct{ id string }

func (covCompleter) Complete(context.Context, string, string, string, string, int) (string, error) {
	return "", nil
}

type covBroker struct{ id string }

func (covBroker) Invoke(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	return nil, nil
}
func (covBroker) SupportedTools(context.Context) map[string]struct{} { return nil }

type covResolver struct{ id string }

func (covResolver) ResolveModel(context.Context, string, string) (ResolvedModel, error) {
	return ResolvedModel{}, nil
}

type covSearcher struct{ id string }

func (covSearcher) Search(context.Context, string, SearchOptions) ([]Hit, error) { return nil, nil }

type covStore struct{ leaf uuid.UUID }

func (covStore) LoadNearest(context.Context) (json.RawMessage, int64, uuid.UUID, error) {
	return nil, 0, uuid.Nil, nil
}
func (covStore) Save(context.Context, uuid.UUID, json.RawMessage, int64) error { return nil }
func (covStore) LoadConversation(context.Context) (json.RawMessage, int64, error) {
	return nil, 0, nil
}
func (covStore) SaveConversation(context.Context, json.RawMessage, int64) error { return nil }
func (s covStore) Leaf() uuid.UUID                                              { return s.leaf }

func TestCallerInfo_RoundTrip(t *testing.T) {
	t.Parallel()
	if got := CallerInfoFrom(t.Context()); got != (CallerInfo{}) {
		t.Errorf("bare context: %+v, want zero", got)
	}
	info := CallerInfo{UserID: uuid.New(), ConversationID: uuid.New(), ActiveContextID: uuid.New()}
	if got := CallerInfoFrom(WithCallerInfo(t.Context(), info)); got != info {
		t.Errorf("got %+v, want %+v", got, info)
	}
}

func TestCompleter_RoundTrip(t *testing.T) {
	t.Parallel()
	base := t.Context()
	if CompleterFrom(base) != nil {
		t.Error("bare context must have no completer")
	}
	if WithCompleter(base, nil) != base {
		t.Error("nil completer must leave the context unchanged")
	}
	if got := CompleterFrom(WithCompleter(base, covCompleter{id: "c"})); got != (covCompleter{id: "c"}) {
		t.Errorf("got %#v", got)
	}
}

func TestDeviceToolBroker_RoundTrip(t *testing.T) {
	t.Parallel()
	base := t.Context()
	if DeviceToolBrokerFrom(base) != nil {
		t.Error("bare context must have no broker")
	}
	if WithDeviceToolBroker(base, nil) != base {
		t.Error("nil broker must leave the context unchanged")
	}
	if got := DeviceToolBrokerFrom(WithDeviceToolBroker(base, covBroker{id: "b"})); got != (covBroker{id: "b"}) {
		t.Errorf("got %#v", got)
	}
}

func TestProviderResolver_RoundTrip(t *testing.T) {
	t.Parallel()
	base := t.Context()
	if ProviderResolverFrom(base) != nil {
		t.Error("bare context must have no resolver")
	}
	if WithProviderResolver(base, nil) != base {
		t.Error("nil resolver must leave the context unchanged")
	}
	if got := ProviderResolverFrom(WithProviderResolver(base, covResolver{id: "r"})); got != (covResolver{id: "r"}) {
		t.Errorf("got %#v", got)
	}
}

func TestSearcher_RoundTrip(t *testing.T) {
	t.Parallel()
	base := t.Context()
	if SearcherFrom(base) != nil {
		t.Error("bare context must have no searcher")
	}
	if WithSearcher(base, nil) != base {
		t.Error("nil searcher must leave the context unchanged")
	}
	if got := SearcherFrom(WithSearcher(base, covSearcher{id: "s"})); got != (covSearcher{id: "s"}) {
		t.Errorf("got %#v", got)
	}
}

func TestPluginStateStore_RoundTrip(t *testing.T) {
	t.Parallel()
	base := t.Context()
	if PluginStateStoreFrom(base) != nil {
		t.Error("bare context must have no state store")
	}
	if WithPluginStateStore(base, nil) != base {
		t.Error("nil store must leave the context unchanged")
	}
	leaf := uuid.New()
	got := PluginStateStoreFrom(WithPluginStateStore(base, covStore{leaf: leaf}))
	if got == nil || got.Leaf() != leaf {
		t.Errorf("got %#v", got)
	}
}

// Each capability has its own key: installing one must not answer for another.
func TestContextKeysAreIndependent(t *testing.T) {
	t.Parallel()
	ctx := WithSearcher(t.Context(), covSearcher{})
	if CompleterFrom(ctx) != nil || DeviceToolBrokerFrom(ctx) != nil || ProviderResolverFrom(ctx) != nil || PluginStateStoreFrom(ctx) != nil {
		t.Error("a searcher leaked into another capability's lookup")
	}
}
