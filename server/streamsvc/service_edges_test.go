package streamsvc

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/stream"
)

func cancelledCtx(parent context.Context) context.Context {
	ctx, cancel := context.WithCancel(parent)
	cancel()
	return ctx
}

// A run row outlives its provider: deleting the provider nulls the column,
// and the run must still be readable.
func TestGetStreamRun_AfterItsProviderWasDeleted(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	svc := NewService(f.q, f.sup)

	src := newFakeSource(1)
	runID, err := f.sup.Start(context.Background(), f.startParams(src.recv(), stream.PurposeAssistantResponse))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	src.ch <- textChunk("hello")
	src.close()
	if err := waitTerminal(t, f.sup, runID, 10*time.Second); err != nil {
		t.Fatalf("waitTerminal: %v", err)
	}
	if err := f.q.DeleteUserModelProvider(context.Background(), f.prov.ID); err != nil {
		t.Fatalf("DeleteUserModelProvider: %v", err)
	}
	row, err := f.sup.Get(context.Background(), runID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if row.ProviderID != nil {
		t.Fatalf("provider_id = %v after the provider was deleted; this test needs it NULL", row.ProviderID)
	}

	resp, err := svc.GetStreamRun(context.Background(), connect.NewRequest(&psmithv1.GetStreamRunRequest{StreamRunId: runID.String()}))
	if err != nil {
		t.Fatalf("GetStreamRun: %v", err)
	}
	run := resp.Msg.StreamRun
	if run.Id != runID.String() || run.ProviderId != "" || run.ModelId != "gpt-test" ||
		run.Status != psmithv1.StreamRunStatus_STREAM_RUN_STATUS_COMPLETED || run.ResultMessageId == nil {
		t.Errorf("run = %+v", run)
	}
}

func TestStreamRunToProto_ProviderID(t *testing.T) {
	t.Parallel()
	id := mustUUID(t)
	if got := streamRunToProto(store.StreamRun{ProviderID: &id}).ProviderId; got != id.String() {
		t.Errorf("provider id = %q, want %s", got, id)
	}
	if got := streamRunToProto(store.StreamRun{}).ProviderId; got != "" {
		t.Errorf("provider id = %q for a run with none", got)
	}
}

func TestListActiveRuns_ConversationFilterValidation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	svc := NewService(f.q, f.sup)
	ctx := authContextForUser(f.user)

	src := newFakeSource(0)
	runID, err := f.sup.Start(context.Background(), f.startParams(src.recv(), stream.PurposeAssistantResponse))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer src.close()

	bad := "not-a-uuid"
	_, err = svc.ListActiveRuns(ctx, connect.NewRequest(&psmithv1.ListActiveRunsRequest{ConversationId: &bad}))
	expectCode(t, err, connect.CodeInvalidArgument)

	// An empty filter is no filter, not a lookup of the nil conversation.
	empty := ""
	resp, err := svc.ListActiveRuns(ctx, connect.NewRequest(&psmithv1.ListActiveRunsRequest{ConversationId: &empty}))
	if err != nil {
		t.Fatalf("ListActiveRuns(empty filter): %v", err)
	}
	if len(resp.Msg.Runs) != 1 || resp.Msg.Runs[0].Id != runID.String() {
		t.Errorf("runs = %v, want the one running run", resp.Msg.Runs)
	}

	// A conversation of the caller's with nothing running.
	other := mustUUID(t).String()
	resp, err = svc.ListActiveRuns(ctx, connect.NewRequest(&psmithv1.ListActiveRunsRequest{ConversationId: &other}))
	if err != nil {
		t.Fatalf("ListActiveRuns(other conversation): %v", err)
	}
	if len(resp.Msg.Runs) != 0 {
		t.Errorf("runs = %v, want none for another conversation", resp.Msg.Runs)
	}
}

// A database failure is Internal, never NotFound: clients drop a run they are
// told doesn't exist.
func TestStoreFailuresAreInternal(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	svc := NewService(f.q, f.sup)

	src := newFakeSource(0)
	runID, err := f.sup.Start(context.Background(), f.startParams(src.recv(), stream.PurposeAssistantResponse))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := f.sup.Cancel(context.Background(), runID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	src.close()
	if err := waitTerminal(t, f.sup, runID, 10*time.Second); err != nil {
		t.Fatalf("waitTerminal: %v", err)
	}

	ctx := cancelledCtx(authContextForUser(f.user))
	_, err = svc.GetStreamRun(ctx, connect.NewRequest(&psmithv1.GetStreamRunRequest{StreamRunId: runID.String()}))
	expectCode(t, err, connect.CodeInternal)
	// The run is finished, so Cancel has to consult the database.
	_, err = svc.CancelStream(ctx, connect.NewRequest(&psmithv1.CancelStreamRequest{StreamRunId: runID.String()}))
	expectCode(t, err, connect.CodeInternal)
	_, err = svc.ListActiveRuns(ctx, connect.NewRequest(&psmithv1.ListActiveRunsRequest{}))
	expectCode(t, err, connect.CodeInternal)
	conv := f.conv.ID.String()
	_, err = svc.ListActiveRuns(ctx, connect.NewRequest(&psmithv1.ListActiveRunsRequest{ConversationId: &conv}))
	expectCode(t, err, connect.CodeInternal)
}

func TestChunkTypeToProto_ContentReset(t *testing.T) {
	t.Parallel()
	if got := chunkTypeToProto(providers.ChunkContentReset); got != psmithv1.ChunkType_CHUNK_TYPE_CONTENT_RESET {
		t.Errorf("content reset maps to %v", got)
	}
}
