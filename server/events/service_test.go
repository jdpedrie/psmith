package events

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/gen/psmith/v1/psmithv1connect"
	"github.com/jdpedrie/psmith/server/auth"
)

// waitSubscribed blocks until the loop has attached to the bus. A publish
// before that point goes nowhere, so tests must not race it.
func waitSubscribed(t *testing.T, bus *Bus, userID uuid.UUID, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if bus.SubscriberCount(userID) == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("subscriber count for %s never reached %d (now %d)", userID, want, bus.SubscriberCount(userID))
}

func waitSent(t *testing.T, out *recordingStream, n int) []*psmithv1.AccountEvent {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got := out.snapshot(); len(got) >= n {
			return got
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("expected %d events on the stream, got %d", n, len(out.snapshot()))
	return nil
}

func TestNewService_NilBusPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("a nil bus would starve every subscriber silently; construction must panic")
		}
	}()
	NewService(nil)
}

func TestRunSubscription_SkipsUnmodelledEventsAndKeepsGoing(t *testing.T) {
	t.Parallel()
	bus := New(nil)
	userID := uuid.New()
	out := newRecordingStream(0)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runSubscription(ctx, bus, userID, out) }()
	waitSubscribed(t, bus, userID, 1)

	convID := uuid.New()
	bus.Publish(Event{Type: EventType(999), UserID: userID})
	bus.Publish(Event{
		Type:         ConversationChanged,
		UserID:       userID,
		Conversation: ConversationPayload{ConversationID: convID, Kind: ConversationChangeDeleted},
	})

	sent := waitSent(t, out, 1)
	cc := sent[0].GetConversationChanged()
	if cc == nil || cc.GetConversationId() != convID.String() ||
		cc.GetKind() != psmithv1.ConversationChangeKind_CONVERSATION_CHANGE_KIND_DELETED {
		t.Errorf("first frame on the wire = %v, want the conversation event (the unknown type must be skipped)", sent[0])
	}

	cancel()
	if err := <-done; err != nil {
		t.Errorf("a client disconnect is a clean end, got %v", err)
	}
	if n := bus.SubscriberCount(userID); n != 0 {
		t.Errorf("subscriber leaked after the loop returned: %d", n)
	}
}

func TestRunSubscription_SendFailureEndsAndDetaches(t *testing.T) {
	t.Parallel()
	bus := New(nil)
	userID := uuid.New()
	out := newRecordingStream(1)
	done := make(chan error, 1)
	go func() { done <- runSubscription(context.Background(), bus, userID, out) }()
	waitSubscribed(t, bus, userID, 1)

	bus.Publish(Event{Type: ProfileChanged, UserID: userID, Profile: ProfilePayload{ProfileID: uuid.New(), Kind: ProfileChangeUpdated}})

	select {
	case err := <-done:
		if err == nil || err.Error() != "client gone" {
			t.Errorf("err = %v, want the send failure", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("loop kept running after a send failed")
	}
	if n := bus.SubscriberCount(userID); n != 0 {
		t.Errorf("a dead client is still subscribed: %d", n)
	}
}

func TestRunSubscription_ChannelClosedUnderneathEndsCleanly(t *testing.T) {
	t.Parallel()
	bus := New(nil)
	userID := uuid.New()
	done := make(chan error, 1)
	go func() { done <- runSubscription(context.Background(), bus, userID, newRecordingStream(0)) }()
	waitSubscribed(t, bus, userID, 1)

	bus.mu.Lock()
	ch := bus.subscribers[userID][0]
	delete(bus.subscribers, userID)
	close(ch)
	bus.mu.Unlock()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("err = %v, want a clean end", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("loop spun on a closed channel instead of returning")
	}
}

func TestEventToProto_EveryTypeAndKind(t *testing.T) {
	t.Parallel()
	id := uuid.New()

	profileKinds := map[ProfileChangeKind]psmithv1.ProfileChangeKind{
		ProfileChangeCreated:     psmithv1.ProfileChangeKind_PROFILE_CHANGE_KIND_CREATED,
		ProfileChangeUpdated:     psmithv1.ProfileChangeKind_PROFILE_CHANGE_KIND_UPDATED,
		ProfileChangeDeleted:     psmithv1.ProfileChangeKind_PROFILE_CHANGE_KIND_DELETED,
		ProfileChangeUnspecified: psmithv1.ProfileChangeKind_PROFILE_CHANGE_KIND_UNSPECIFIED,
		ProfileChangeKind(42):    psmithv1.ProfileChangeKind_PROFILE_CHANGE_KIND_UNSPECIFIED,
	}
	for in, want := range profileKinds {
		got := eventToProto(Event{Type: ProfileChanged, Profile: ProfilePayload{ProfileID: id, Kind: in}}).GetProfileChanged()
		if got == nil || got.GetProfileId() != id.String() || got.GetKind() != want {
			t.Errorf("profile kind %d -> %v, want %v", in, got, want)
		}
	}

	conversationKinds := map[ConversationChangeKind]psmithv1.ConversationChangeKind{
		ConversationChangeCreated:     psmithv1.ConversationChangeKind_CONVERSATION_CHANGE_KIND_CREATED,
		ConversationChangeUpdated:     psmithv1.ConversationChangeKind_CONVERSATION_CHANGE_KIND_UPDATED,
		ConversationChangeDeleted:     psmithv1.ConversationChangeKind_CONVERSATION_CHANGE_KIND_DELETED,
		ConversationChangeUnspecified: psmithv1.ConversationChangeKind_CONVERSATION_CHANGE_KIND_UNSPECIFIED,
		ConversationChangeKind(42):    psmithv1.ConversationChangeKind_CONVERSATION_CHANGE_KIND_UNSPECIFIED,
	}
	for in, want := range conversationKinds {
		got := eventToProto(Event{Type: ConversationChanged, Conversation: ConversationPayload{ConversationID: id, Kind: in}}).GetConversationChanged()
		if got == nil || got.GetConversationId() != id.String() || got.GetKind() != want {
			t.Errorf("conversation kind %d -> %v, want %v", in, got, want)
		}
	}

	providerKinds := map[ProviderChangeKind]psmithv1.ProviderChangeKind{
		ProviderChangeCreated:     psmithv1.ProviderChangeKind_PROVIDER_CHANGE_KIND_CREATED,
		ProviderChangeUpdated:     psmithv1.ProviderChangeKind_PROVIDER_CHANGE_KIND_UPDATED,
		ProviderChangeDeleted:     psmithv1.ProviderChangeKind_PROVIDER_CHANGE_KIND_DELETED,
		ProviderChangeUnspecified: psmithv1.ProviderChangeKind_PROVIDER_CHANGE_KIND_UNSPECIFIED,
		ProviderChangeKind(42):    psmithv1.ProviderChangeKind_PROVIDER_CHANGE_KIND_UNSPECIFIED,
	}
	for in, want := range providerKinds {
		ev := eventToProto(Event{Type: ProviderChanged, OriginClientID: "mac-1", Provider: ProviderPayload{ProviderID: id, Kind: in}})
		got := ev.GetProviderChanged()
		if got == nil || got.GetProviderId() != id.String() || got.GetKind() != want {
			t.Errorf("provider kind %d -> %v, want %v", in, got, want)
		}
		if ev.GetOriginClientId() != "mac-1" {
			t.Errorf("origin dropped on a provider event: %q", ev.GetOriginClientId())
		}
	}

	if got := eventToProto(Event{Type: EventType(999), OriginClientID: "mac-1"}); got != nil {
		t.Errorf("an event type the proto doesn't model must translate to nil, got %v", got)
	}
}

// --- the Connect handler -----------------------------------------------------

// eventsServer mounts the real handler. A request carrying X-Test-User is
// authenticated as that user, standing in for the auth interceptor.
func eventsServer(t *testing.T, bus *Bus) psmithv1connect.EventsServiceClient {
	t.Helper()
	path, handler := psmithv1connect.NewEventsServiceHandler(NewService(bus))
	mux := http.NewServeMux()
	mux.Handle(path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if raw := r.Header.Get("X-Test-User"); raw != "" {
			r = r.WithContext(auth.ContextWithUser(r.Context(), auth.User{ID: uuid.MustParse(raw)}))
		}
		handler.ServeHTTP(w, r)
	}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return psmithv1connect.NewEventsServiceClient(srv.Client(), srv.URL)
}

func TestSubscribeAccountEvents_RequiresAuth(t *testing.T) {
	t.Parallel()
	bus := New(nil)
	client := eventsServer(t, bus)

	stream, err := client.SubscribeAccountEvents(context.Background(), connect.NewRequest(&psmithv1.SubscribeAccountEventsRequest{}))
	if err == nil {
		defer stream.Close()
		if stream.Receive() {
			t.Fatalf("an unauthenticated subscriber received %v", stream.Msg())
		}
		err = stream.Err()
	}
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("err = %v, want unauthenticated", err)
	}
}

func TestSubscribeAccountEvents_DeliversOnlyTheCallersEvents(t *testing.T) {
	t.Parallel()
	bus := New(nil)
	client := eventsServer(t, bus)
	alice, bob := uuid.New(), uuid.New()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := connect.NewRequest(&psmithv1.SubscribeAccountEventsRequest{})
	req.Header().Set("X-Test-User", alice.String())
	// Response headers go out with the first frame, so the client call does
	// not return until something is published. Open it in the background and
	// publish once the handler has attached to the bus.
	type opened struct {
		stream *connect.ServerStreamForClient[psmithv1.AccountEvent]
		err    error
	}
	openCh := make(chan opened, 1)
	go func() {
		stream, err := client.SubscribeAccountEvents(ctx, req)
		openCh <- opened{stream, err}
	}()
	waitSubscribed(t, bus, alice, 1)

	bobsProfile, alicesProfile := uuid.New(), uuid.New()
	bus.Publish(Event{Type: ProfileChanged, UserID: bob, Profile: ProfilePayload{ProfileID: bobsProfile, Kind: ProfileChangeCreated}})
	bus.Publish(Event{
		Type:           ProfileChanged,
		UserID:         alice,
		OriginClientID: "ios-7",
		Profile:        ProfilePayload{ProfileID: alicesProfile, Kind: ProfileChangeUpdated},
	})

	var stream *connect.ServerStreamForClient[psmithv1.AccountEvent]
	select {
	case o := <-openCh:
		if o.err != nil {
			t.Fatalf("SubscribeAccountEvents: %v", o.err)
		}
		stream = o.stream
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not open after an event was published")
	}
	defer stream.Close()

	if !stream.Receive() {
		t.Fatalf("no event received: %v", stream.Err())
	}
	got := stream.Msg()
	pc := got.GetProfileChanged()
	if pc == nil || pc.GetProfileId() != alicesProfile.String() ||
		pc.GetKind() != psmithv1.ProfileChangeKind_PROFILE_CHANGE_KIND_UPDATED {
		t.Errorf("first event = %v, want alice's profile update (bob's must never arrive)", got)
	}
	if got.GetOriginClientId() != "ios-7" {
		t.Errorf("origin = %q", got.GetOriginClientId())
	}

	// Hanging up releases the server-side subscription.
	cancel()
	for stream.Receive() {
	}
	if err := stream.Err(); err != nil && !errors.Is(err, context.Canceled) && connect.CodeOf(err) != connect.CodeCanceled {
		t.Errorf("stream ended with %v, want cancellation", err)
	}
	waitSubscribed(t, bus, alice, 0)
}
