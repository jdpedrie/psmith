package conversations

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/server/store"
)

func TestToolCallsFromJSON(t *testing.T) {
	t.Parallel()
	if got := toolCallsFromJSON(nil); got != nil {
		t.Errorf("empty payload = %+v", got)
	}
	if got := toolCallsFromJSON([]byte(`{"not":"an array"}`)); got != nil {
		t.Errorf("wrong shape should yield nil, got %+v", got)
	}
	got := toolCallsFromJSON([]byte(`[
		{"id":"a","name":"lookup","input":{"q":1},"output":{"ok":true},"elapsed_ms":42,"provider_opaque":"sig"},
		{"id":"b","name":"boom","input":{},"error":"nope"}
	]`))
	if len(got) != 2 {
		t.Fatalf("calls = %+v", got)
	}
	a, b := got[0], got[1]
	if a.Id != "a" || a.Name != "lookup" || string(a.Input) != `{"q":1}` || string(a.Output) != `{"ok":true}` ||
		a.ElapsedMs != 42 || a.Error != nil || a.ProviderOpaque == nil || *a.ProviderOpaque != "sig" {
		t.Errorf("call a = %+v", a)
	}
	if b.Error == nil || *b.Error != "nope" || len(b.Output) != 0 || b.ProviderOpaque != nil {
		t.Errorf("call b = %+v", b)
	}
}

func TestDeviceFactConversion(t *testing.T) {
	t.Parallel()
	if got := deviceFactsFromProto(nil); got != nil {
		t.Errorf("no facts = %v", got)
	}
	got := deviceFactsFromProto([]*psmithv1.DeviceFact{
		{Key: psmithv1.DeviceFactKey_DEVICE_FACT_KEY_LOCALE, Value: "en_GB"},
		nil,
		{Key: psmithv1.DeviceFactKey_DEVICE_FACT_KEY_TIMEZONE, Value: "Europe/London"},
		{Key: psmithv1.DeviceFactKey_DEVICE_FACT_KEY_UNSPECIFIED, Value: "dropped"},
		{Key: psmithv1.DeviceFactKey(9999), Value: "also dropped"},
	})
	if len(got) != 2 || got[pluginapi.DeviceFactKeyLocale] != "en_GB" || got[pluginapi.DeviceFactKeyTimezone] != "Europe/London" {
		t.Errorf("facts = %v", got)
	}
	// Only unknown keys: nil rather than an empty map.
	if got := deviceFactsFromProto([]*psmithv1.DeviceFact{{Key: psmithv1.DeviceFactKey_DEVICE_FACT_KEY_UNSPECIFIED, Value: "x"}}); got != nil {
		t.Errorf("unknown-only facts = %v", got)
	}

	// Every defined key survives the enum → string → enum round trip.
	for _, k := range []psmithv1.DeviceFactKey{
		psmithv1.DeviceFactKey_DEVICE_FACT_KEY_LOCALE,
		psmithv1.DeviceFactKey_DEVICE_FACT_KEY_TIMEZONE,
		psmithv1.DeviceFactKey_DEVICE_FACT_KEY_PLATFORM,
		psmithv1.DeviceFactKey_DEVICE_FACT_KEY_LOCATION_CITY,
		psmithv1.DeviceFactKey_DEVICE_FACT_KEY_LOCATION_COORDS,
	} {
		s := deviceFactKeyToString(k)
		if s == "" {
			t.Errorf("%v has no string form", k)
		}
		if back := deviceFactKeyFromString(s); back != k {
			t.Errorf("%v → %q → %v", k, s, back)
		}
	}
	if deviceFactKeyFromString("made_up") != psmithv1.DeviceFactKey_DEVICE_FACT_KEY_UNSPECIFIED {
		t.Error("unknown string should map to UNSPECIFIED")
	}
}

func TestRoleConversions(t *testing.T) {
	t.Parallel()
	roles := map[psmithv1.MessageRole]string{
		psmithv1.MessageRole_MESSAGE_ROLE_SYSTEM:              "system",
		psmithv1.MessageRole_MESSAGE_ROLE_CONTEXT:             "context",
		psmithv1.MessageRole_MESSAGE_ROLE_USER:                "user",
		psmithv1.MessageRole_MESSAGE_ROLE_ASSISTANT:           "assistant",
		psmithv1.MessageRole_MESSAGE_ROLE_COMPRESSION_SUMMARY: "compression_summary",
	}
	for enum, str := range roles {
		if got := roleProtoToString(enum); got != str {
			t.Errorf("roleProtoToString(%v) = %q", enum, got)
		}
		if got := roleStringToEnum(str); got != enum {
			t.Errorf("roleStringToEnum(%q) = %v", str, got)
		}
		if got, err := messageRoleToStorage(enum); err != nil || got != str {
			t.Errorf("messageRoleToStorage(%v) = %q, %v", enum, got, err)
		}
	}
	if roleProtoToString(psmithv1.MessageRole_MESSAGE_ROLE_UNSPECIFIED) != "" {
		t.Error("unspecified role should have no string form")
	}
	if roleStringToEnum("tool") != psmithv1.MessageRole_MESSAGE_ROLE_UNSPECIFIED {
		t.Error("unknown stored role should map to UNSPECIFIED")
	}
	if _, err := messageRoleToStorage(psmithv1.MessageRole_MESSAGE_ROLE_UNSPECIFIED); err == nil {
		t.Error("unspecified role must not be storable")
	}
	if !roleEditable("user") || !roleEditable("assistant") || roleEditable("system") || roleEditable("compression_summary") {
		t.Error("only user and assistant roles are editable")
	}
}

func TestStreamRunConversions(t *testing.T) {
	t.Parallel()
	statuses := map[string]psmithv1.StreamRunStatus{
		"running":     psmithv1.StreamRunStatus_STREAM_RUN_STATUS_RUNNING,
		"completed":   psmithv1.StreamRunStatus_STREAM_RUN_STATUS_COMPLETED,
		"errored":     psmithv1.StreamRunStatus_STREAM_RUN_STATUS_ERRORED,
		"cancelled":   psmithv1.StreamRunStatus_STREAM_RUN_STATUS_CANCELLED,
		"interrupted": psmithv1.StreamRunStatus_STREAM_RUN_STATUS_INTERRUPTED,
		"mystery":     psmithv1.StreamRunStatus_STREAM_RUN_STATUS_UNSPECIFIED,
	}
	for in, want := range statuses {
		if got := statusToProto(in); got != want {
			t.Errorf("statusToProto(%q) = %v", in, got)
		}
	}
	if purposeToProto("assistant_response") != psmithv1.StreamRunPurpose_STREAM_RUN_PURPOSE_ASSISTANT_RESPONSE ||
		purposeToProto("compression") != psmithv1.StreamRunPurpose_STREAM_RUN_PURPOSE_COMPRESSION ||
		purposeToProto("mystery") != psmithv1.StreamRunPurpose_STREAM_RUN_PURPOSE_UNSPECIFIED {
		t.Error("purposeToProto mapping wrong")
	}

	parent, result, resultCtx := uuid.New(), uuid.New(), uuid.New()
	ended := time.Now().UTC()
	prov := uuid.New()
	run := streamRunToProto(store.StreamRun{
		ID: uuid.New(), ConversationID: uuid.New(), ContextID: uuid.New(), ProviderID: &prov, ModelID: "m",
		Status: "completed", Purpose: "compression", StartedAt: ended.Add(-time.Second), EndedAt: &ended,
		ParentMessageID: &parent, ResultMessageID: &result, ResultContextID: &resultCtx,
		ErrorPayload: []byte(`{"message":"x"}`),
	})
	if run.GetParentMessageId() != parent.String() || run.GetResultMessageId() != result.String() ||
		run.GetResultContextId() != resultCtx.String() || !run.EndedAt.AsTime().Equal(ended) ||
		run.Purpose != psmithv1.StreamRunPurpose_STREAM_RUN_PURPOSE_COMPRESSION || string(run.ErrorPayload) != `{"message":"x"}` {
		t.Errorf("run = %+v", run)
	}
	if run.ProviderId != prov.String() {
		t.Errorf("provider id = %q", run.ProviderId)
	}
	// A run whose provider has since been deleted has a NULL provider_id.
	bare := streamRunToProto(store.StreamRun{ID: uuid.New(), Status: "running", StartedAt: ended})
	if bare.ProviderId != "" {
		t.Errorf("a provider-less run should have an empty provider id, got %q", bare.ProviderId)
	}
	if bare.ParentMessageId != nil || bare.ResultMessageId != nil || bare.ResultContextId != nil || bare.EndedAt != nil {
		t.Errorf("optional fields should stay unset: %+v", bare)
	}
}

func TestContentPartsToProto(t *testing.T) {
	t.Parallel()
	if contentPartsToProto(nil) != nil {
		t.Error("no parts should leave the field unset")
	}
	if got := contentPartsToProto([]pluginapi.ContentPart{pluginapi.NewTextPart("")}); got != nil {
		t.Errorf("only empty text should leave the field unset, got %+v", got)
	}
	got := contentPartsToProto([]pluginapi.ContentPart{
		pluginapi.NewTextPart("before"),
		pluginapi.NewTextPart(""),
		pluginapi.NewFragmentPart("choice_list", []byte(`{"n":2}`), "k1"),
	})
	if len(got) != 2 {
		t.Fatalf("fragments = %+v", got)
	}
	if got[0].Component != "text" || string(got[0].Props) != `{"text":"before"}` {
		t.Errorf("text fragment = %+v", got[0])
	}
	if got[1].Component != "choice_list" || string(got[1].Props) != `{"n":2}` || got[1].Key != "k1" {
		t.Errorf("component fragment = %+v", got[1])
	}
}

func TestSmallConverters(t *testing.T) {
	t.Parallel()

	for mime, want := range map[string]string{
		"image/png": "image", "audio/mpeg": "audio", "video/mp4": "video",
		"application/pdf": "document", "": "document",
	} {
		if got := attachmentKindFromMime(mime); got != want {
			t.Errorf("attachmentKindFromMime(%q) = %q, want %q", mime, got, want)
		}
	}

	name, empty := "report.pdf", ""
	fileID := uuid.New()
	att := attachmentRowToProto(store.ListAttachmentsForMessagesRow{
		FileID: fileID, Kind: "document", MimeType: "application/pdf", Sha256: "abc", RoleHint: "user_supplied",
		SizeBytes: 9, OriginalFilename: &name,
	})
	if att.FileId != fileID.String() || att.GetOriginalFilename() != "report.pdf" || att.SizeBytes != 9 || att.RoleHint != "user_supplied" {
		t.Errorf("attachment = %+v", att)
	}
	if got := attachmentRowToProto(store.ListAttachmentsForMessagesRow{OriginalFilename: &empty}); got.OriginalFilename != nil {
		t.Error("an empty filename should stay unset")
	}

	parent, leaf := uuid.New(), uuid.New()
	title := "Chapter 2"
	cx := listContextRowToProto(store.ListContextsByConversationRow{
		ID: uuid.New(), ConversationID: uuid.New(), ParentContextID: &parent, CurrentLeafMessageID: &leaf,
		Title: &title, MessageCount: 12, LastMessageTotalTokens: 345,
	})
	if cx.GetParentContextId() != parent.String() || cx.GetCurrentLeafMessageId() != leaf.String() ||
		cx.GetTitle() != "Chapter 2" || cx.MessageCount != 12 || cx.LastMessageTotalTokens != 345 {
		t.Errorf("context = %+v", cx)
	}
	root := listContextRowToProto(store.ListContextsByConversationRow{ID: uuid.New()})
	if root.ParentContextId != nil || root.CurrentLeafMessageId != nil || root.Title != nil {
		t.Errorf("a root context should leave optionals unset: %+v", root)
	}

	if s, err := settingsFromJSON(nil); s != nil || err != nil {
		t.Errorf("empty settings = %v, %v", s, err)
	}
	if _, err := settingsFromJSON([]byte(`{"defaultProviderId": 5}`)); err == nil {
		t.Error("settings of the wrong shape should fail to decode")
	}
	if _, err := conversationToProto(store.Conversation{Settings: []byte(`[`)}, ""); err == nil {
		t.Error("a conversation with undecodable settings should not convert")
	}

	if numericToFloat64Ptr(pgtype.Numeric{}) != nil {
		t.Error("NULL numeric should be nil")
	}
	if numericToFloat64Ptr(pgtype.Numeric{Valid: true, NaN: true}) == nil {
		// NaN converts to a float; the point is that it must not panic.
		t.Log("NaN numeric converted to nil")
	}

	applyDisplay(nil, nil) // must not panic on a nil message

	if decodeCallSettingsBytes(nil) != nil || decodeCallSettingsBytes([]byte(`not json`)) != nil {
		t.Error("empty or malformed model settings contribute nothing")
	}
	if extractProfileCallSettings(nil) != nil ||
		extractProfileCallSettings([]byte(`not json`)) != nil ||
		extractProfileCallSettings([]byte(`{"default_model_id":"m"}`)) != nil ||
		extractProfileCallSettings([]byte(`{"call_settings":"wrong type"}`)) != nil {
		t.Error("profile defaults without usable call_settings contribute nothing")
	}
	if cs := extractProfileCallSettings([]byte(`{"call_settings":{"temperature":0.25}}`)); cs == nil || cs.GetTemperature() != 0.25 {
		t.Errorf("profile call settings = %+v", cs)
	}
	if extractConversationCallSettings(nil) != nil || extractConversationCallSettings([]byte(`[`)) != nil {
		t.Error("empty or malformed conversation settings contribute nothing")
	}
}

func TestErrorTextFromPayload_EdgeShapes(t *testing.T) {
	t.Parallel()
	if got := errorTextFromPayload([]byte("   \n ")); got != "" {
		t.Errorf("whitespace-only payload = %q", got)
	}
	if got := errorTextFromPayload([]byte(`{"detail":[{"message":"field required"}]}`)); got != "field required" {
		t.Errorf("detail[].message = %q", got)
	}
	long := strings.Repeat("stack frame ", 100)
	got := errorTextFromPayload([]byte(long))
	if !strings.HasSuffix(got, "…") || len(got) != 512+len("…") {
		t.Errorf("long plaintext should be capped at 512 bytes plus an ellipsis, got %d bytes", len(got))
	}
}
