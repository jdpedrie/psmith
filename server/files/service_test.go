package files

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/gen/psmith/v1/psmithv1connect"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/storage"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/testutil"
)

var testKey = DeriveSigningKey([]byte("files-service-test-master-key"))

// flakyStorage wraps a real backend and fails Put on demand.
type flakyStorage struct {
	storage.Storage
	putErr error
}

func (s *flakyStorage) Put(ctx context.Context, userID uuid.UUID, sum, mime string, data io.Reader) error {
	if s.putErr != nil {
		return s.putErr
	}
	return s.Storage.Put(ctx, userID, sum, mime, data)
}

type fixture struct {
	svc     *Service
	queries *store.Queries
	pool    *pgxpool.Pool
	blobs   *flakyStorage
	alice   store.User
	bob     store.User
	now     time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	pool := testutil.Pool(t)
	q := store.New(pool)
	fs, err := storage.NewFS(t.TempDir())
	if err != nil {
		t.Fatalf("storage.NewFS: %v", err)
	}
	f := &fixture{
		queries: q,
		pool:    pool,
		blobs:   &flakyStorage{Storage: fs},
		now:     time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC),
	}
	f.svc = NewService(q, f.blobs, testKey, "https://psmith.example.test")
	f.svc.nowFn = func() time.Time { return f.now }
	f.alice = mustUser(t, q, "alice")
	f.bob = mustUser(t, q, "bob")
	return f
}

func mustUser(t *testing.T, q *store.Queries, name string) store.User {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid: %v", err)
	}
	u, err := q.CreateUser(context.Background(), store.CreateUserParams{ID: id, Username: name, PasswordHash: "x"})
	if err != nil {
		t.Fatalf("CreateUser(%s): %v", name, err)
	}
	return u
}

func ctxAs(u store.User) context.Context {
	return auth.ContextWithUser(context.Background(), auth.User{ID: u.ID, Username: u.Username})
}

func sha(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func assertCode(t *testing.T, err error, want connect.Code, contains string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %v error, got nil", want)
	}
	if got := connect.CodeOf(err); got != want {
		t.Fatalf("code = %v, want %v (err: %v)", got, want, err)
	}
	if !strings.Contains(err.Error(), contains) {
		t.Fatalf("error %q does not mention %q", err, contains)
	}
}

// uploadClient serves the real Connect handler with the given user attached
// the way the auth interceptor would, and returns a client for it.
func uploadClient(t *testing.T, f *fixture, as auth.User) psmithv1connect.FilesServiceClient {
	t.Helper()
	path, handler := psmithv1connect.NewFilesServiceHandler(f.svc)
	mux := http.NewServeMux()
	mux.Handle(path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), as)))
	}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return psmithv1connect.NewFilesServiceClient(srv.Client(), srv.URL)
}

func header(mime string, size int64, filename *string) *psmithv1.UploadFileRequest {
	return &psmithv1.UploadFileRequest{Body: &psmithv1.UploadFileRequest_Header{
		Header: &psmithv1.UploadFileHeader{MimeType: mime, SizeBytes: size, OriginalFilename: filename},
	}}
}

func chunk(b []byte) *psmithv1.UploadFileRequest {
	return &psmithv1.UploadFileRequest{Body: &psmithv1.UploadFileRequest_Chunk{Chunk: b}}
}

func upload(t *testing.T, client psmithv1connect.FilesServiceClient, msgs ...*psmithv1.UploadFileRequest) (*psmithv1.UploadFileResponse, error) {
	t.Helper()
	stream := client.UploadFile(context.Background())
	for _, m := range msgs {
		// A send can fail once the server has already rejected the stream;
		// the real error comes back from CloseAndReceive.
		if err := stream.Send(m); err != nil {
			break
		}
	}
	resp, err := stream.CloseAndReceive()
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

func readBlob(t *testing.T, f *fixture, userID uuid.UUID, sum string) []byte {
	t.Helper()
	rc, err := f.blobs.Get(context.Background(), userID, sum)
	if err != nil {
		t.Fatalf("storage Get: %v", err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read blob: %v", err)
	}
	return b
}

// --- UploadFile --------------------------------------------------------------

func TestUploadFile_StoresBytesAndRow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	client := uploadClient(t, f, auth.User{ID: f.alice.ID})
	data := []byte("hello, attachment world")
	name := "notes.txt"

	resp, err := upload(t, client, header("text/plain", int64(len(data)), &name), chunk(data[:5]), chunk(data[5:]))
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if resp.GetSha256() != sha(data) || resp.GetMimeType() != "text/plain" ||
		resp.GetSizeBytes() != int64(len(data)) || resp.GetOriginalFilename() != "notes.txt" || resp.GetCreatedAt() == nil {
		t.Errorf("response = %+v", resp)
	}

	row, err := f.queries.GetFile(context.Background(), uuid.MustParse(resp.GetFileId()))
	if err != nil {
		t.Fatalf("GetFile: %v", err)
	}
	if row.UserID != f.alice.ID || row.Sha256 != sha(data) || row.SizeBytes != int64(len(data)) || row.MimeType != "text/plain" {
		t.Errorf("row = %+v", row)
	}
	if got := readBlob(t, f, f.alice.ID, sha(data)); !bytes.Equal(got, data) {
		t.Errorf("stored bytes = %q, want %q", got, data)
	}
}

func TestUploadFile_SameBytesTwiceReusesTheRow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	client := uploadClient(t, f, auth.User{ID: f.alice.ID})
	data := []byte("identical content")

	first, err := upload(t, client, header("image/png", int64(len(data)), nil), chunk(data))
	if err != nil {
		t.Fatalf("first upload: %v", err)
	}
	second, err := upload(t, client, header("image/png", int64(len(data)), nil), chunk(data))
	if err != nil {
		t.Fatalf("second upload: %v", err)
	}
	if first.GetFileId() != second.GetFileId() {
		t.Errorf("re-upload minted a new file id: %s then %s", first.GetFileId(), second.GetFileId())
	}

	// The same bytes from another user are a separate file.
	bobs, err := upload(t, uploadClient(t, f, auth.User{ID: f.bob.ID}), header("image/png", int64(len(data)), nil), chunk(data))
	if err != nil {
		t.Fatalf("bob upload: %v", err)
	}
	if bobs.GetFileId() == first.GetFileId() {
		t.Error("dedup crossed the user boundary")
	}
}

func TestUploadFile_RejectsMalformedStreams(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	client := uploadClient(t, f, auth.User{ID: f.alice.ID})
	data := []byte("0123456789")

	cases := []struct {
		name string
		msgs []*psmithv1.UploadFileRequest
		want string
	}{
		{"no messages", nil, "missing header"},
		{"chunk before header", []*psmithv1.UploadFileRequest{chunk(data)}, "chunk before header"},
		{"two headers", []*psmithv1.UploadFileRequest{header("text/plain", 10, nil), header("text/plain", 10, nil)}, "multiple headers"},
		{"no mime type", []*psmithv1.UploadFileRequest{header("", 10, nil), chunk(data)}, "mime_type required"},
		{"zero size", []*psmithv1.UploadFileRequest{header("text/plain", 0, nil)}, "size_bytes required"},
		{"declared over the cap", []*psmithv1.UploadFileRequest{header("text/plain", MaxUploadSize+1, nil)}, "byte cap"},
		{"more bytes than declared", []*psmithv1.UploadFileRequest{header("text/plain", 4, nil), chunk(data)}, "exceeds declared size"},
		{"fewer bytes than declared", []*psmithv1.UploadFileRequest{header("text/plain", 20, nil), chunk(data)}, "declared 20 bytes, got 10"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := upload(t, client, tc.msgs...)
			assertCode(t, err, connect.CodeInvalidArgument, tc.want)
		})
	}

	rows, err := f.queries.ListFilesForUser(context.Background(), store.ListFilesForUserParams{UserID: f.alice.ID, Limit: 10})
	if err != nil {
		t.Fatalf("ListFilesForUser: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("rejected uploads left %d file rows", len(rows))
	}
}

func TestUploadFile_StorageFailureLeavesNoRow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.blobs.putErr = errors.New("disk full")
	data := []byte("doomed")

	_, err := upload(t, uploadClient(t, f, auth.User{ID: f.alice.ID}), header("text/plain", int64(len(data)), nil), chunk(data))
	assertCode(t, err, connect.CodeInternal, "storage put: disk full")

	rows, err := f.queries.ListFilesForUser(context.Background(), store.ListFilesForUserParams{UserID: f.alice.ID, Limit: 10})
	if err != nil {
		t.Fatalf("ListFilesForUser: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("a failed storage write must not create a file row, found %d", len(rows))
	}
}

func TestUploadFile_RowFailureIsInternal(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	data := []byte("orphan")
	// A caller with no users row trips the files.user_id foreign key.
	_, err := upload(t, uploadClient(t, f, auth.User{ID: uuid.New()}), header("text/plain", int64(len(data)), nil), chunk(data))
	assertCode(t, err, connect.CodeInternal, "create file row")
}

// --- Store -------------------------------------------------------------------

func TestStore_PersistsBlobAndRow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	data := []byte("in-memory upload")

	id, err := f.svc.Store(ctx, f.alice.ID, "application/pdf", "report.pdf", data)
	if err != nil {
		t.Fatalf("Store: %v", err)
	}
	row, err := f.queries.GetFile(ctx, uuid.MustParse(id))
	if err != nil {
		t.Fatalf("GetFile: %v", err)
	}
	if row.UserID != f.alice.ID || row.MimeType != "application/pdf" || row.SizeBytes != int64(len(data)) ||
		row.Sha256 != sha(data) || row.OriginalFilename == nil || *row.OriginalFilename != "report.pdf" {
		t.Errorf("row = %+v", row)
	}
	if got := readBlob(t, f, f.alice.ID, sha(data)); !bytes.Equal(got, data) {
		t.Errorf("stored bytes = %q", got)
	}

	// An empty filename is stored as NULL, not as "".
	anon, err := f.svc.Store(ctx, f.alice.ID, "image/png", "", []byte("no name"))
	if err != nil {
		t.Fatalf("Store without filename: %v", err)
	}
	row, err = f.queries.GetFile(ctx, uuid.MustParse(anon))
	if err != nil {
		t.Fatalf("GetFile: %v", err)
	}
	if row.OriginalFilename != nil {
		t.Errorf("OriginalFilename = %q, want NULL", *row.OriginalFilename)
	}
}

func TestStore_Rejections(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()

	if _, err := f.svc.Store(ctx, f.alice.ID, "", "x.bin", []byte("x")); err == nil || !strings.Contains(err.Error(), "mime_type required") {
		t.Errorf("empty mime: err = %v", err)
	}
	if _, err := f.svc.Store(ctx, f.alice.ID, "application/octet-stream", "big.bin", make([]byte, MaxUploadSize+1)); err == nil || !strings.Contains(err.Error(), "byte cap") {
		t.Errorf("oversized: err = %v", err)
	}
	if _, err := f.svc.Store(ctx, uuid.New(), "text/plain", "", []byte("no such user")); err == nil || !strings.Contains(err.Error(), "create file row") {
		t.Errorf("unknown user: err = %v", err)
	}

	f.blobs.putErr = errors.New("bucket gone")
	if _, err := f.svc.Store(ctx, f.alice.ID, "text/plain", "", []byte("x")); err == nil || !strings.Contains(err.Error(), "storage put: bucket gone") {
		t.Errorf("storage failure: err = %v", err)
	}

	rows, err := f.queries.ListFilesForUser(ctx, store.ListFilesForUserParams{UserID: f.alice.ID, Limit: 10})
	if err != nil {
		t.Fatalf("ListFilesForUser: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("rejected stores left %d rows", len(rows))
	}
}

// --- GetFileURL --------------------------------------------------------------

func TestGetFileURL_SignsForTheOwner(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	id, err := f.svc.Store(context.Background(), f.alice.ID, "image/png", "", []byte("png bytes"))
	if err != nil {
		t.Fatalf("Store: %v", err)
	}

	resp, err := f.svc.GetFileURL(ctxAs(f.alice), connect.NewRequest(&psmithv1.GetFileURLRequest{FileId: id}))
	if err != nil {
		t.Fatalf("GetFileURL: %v", err)
	}
	if want := f.now.Add(SignedURLTTL); !resp.Msg.GetExpiresAt().AsTime().Equal(want) {
		t.Errorf("expires_at = %v, want %v", resp.Msg.GetExpiresAt().AsTime(), want)
	}
	u, err := url.Parse(resp.Msg.GetUrl())
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	if u.Scheme+"://"+u.Host != "https://psmith.example.test" || u.Path != "/files/"+id {
		t.Errorf("url = %s", resp.Msg.GetUrl())
	}
	owner, err := VerifyToken(testKey, u.Query().Get("token"), uuid.MustParse(id), f.now)
	if err != nil {
		t.Fatalf("minted token does not verify: %v", err)
	}
	if owner != f.alice.ID {
		t.Errorf("token authenticates %v, want the caller %v", owner, f.alice.ID)
	}
	if _, err := VerifyToken(testKey, u.Query().Get("token"), uuid.MustParse(id), f.now.Add(SignedURLTTL+time.Second)); err == nil {
		t.Error("token still valid after its TTL")
	}
}

func TestGetFileURL_Refusals(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	id, err := f.svc.Store(context.Background(), f.alice.ID, "image/png", "", []byte("alice only"))
	if err != nil {
		t.Fatalf("Store: %v", err)
	}
	get := func(u store.User, fileID string) error {
		_, err := f.svc.GetFileURL(ctxAs(u), connect.NewRequest(&psmithv1.GetFileURLRequest{FileId: fileID}))
		return err
	}
	assertCode(t, get(f.alice, "not-a-uuid"), connect.CodeInvalidArgument, "invalid file_id")
	assertCode(t, get(f.alice, uuid.NewString()), connect.CodeNotFound, "file not found")
	// Another user's file reads exactly like a missing one.
	assertCode(t, get(f.bob, id), connect.CodeNotFound, "file not found")
}

// --- ListFiles ---------------------------------------------------------------

func TestListFiles_ScopedAndLimited(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	for _, content := range []string{"one", "two", "three"} {
		if _, err := f.svc.Store(ctx, f.alice.ID, "text/plain", content+".txt", []byte(content)); err != nil {
			t.Fatalf("Store: %v", err)
		}
	}
	if _, err := f.svc.Store(ctx, f.bob.ID, "text/plain", "bob.txt", []byte("bob")); err != nil {
		t.Fatalf("Store: %v", err)
	}
	list := func(u store.User, limit *int32) []*psmithv1.FileMeta {
		t.Helper()
		resp, err := f.svc.ListFiles(ctxAs(u), connect.NewRequest(&psmithv1.ListFilesRequest{Limit: limit}))
		if err != nil {
			t.Fatalf("ListFiles: %v", err)
		}
		return resp.Msg.GetFiles()
	}
	ptr := func(v int32) *int32 { return &v }

	all := list(f.alice, nil)
	if len(all) != 3 {
		t.Fatalf("alice should see her 3 files, got %d", len(all))
	}
	names := map[string]bool{}
	for _, m := range all {
		names[m.GetOriginalFilename()] = true
		if m.GetId() == "" || m.GetSha256() == "" || m.GetMimeType() != "text/plain" || m.GetCreatedAt() == nil {
			t.Errorf("incomplete metadata: %+v", m)
		}
	}
	if names["bob.txt"] || !names["one.txt"] || !names["two.txt"] || !names["three.txt"] {
		t.Errorf("wrong set of files: %v", names)
	}
	var three *psmithv1.FileMeta
	for _, m := range all {
		if m.GetOriginalFilename() == "three.txt" {
			three = m
		}
	}
	if three.GetSizeBytes() != 5 || three.GetSha256() != sha([]byte("three")) {
		t.Errorf("three.txt metadata = %+v", three)
	}

	if got := list(f.alice, ptr(2)); len(got) != 2 {
		t.Errorf("limit 2 returned %d", len(got))
	}
	// Non-positive and oversized limits fall back to sane bounds rather than erroring.
	for _, lim := range []int32{0, -4, 100_000} {
		if got := list(f.alice, ptr(lim)); len(got) != 3 {
			t.Errorf("limit %d returned %d files, want all 3", lim, len(got))
		}
	}
	if got := list(f.bob, nil); len(got) != 1 || got[0].GetOriginalFilename() != "bob.txt" {
		t.Errorf("bob's list = %v", got)
	}
}

func TestListFiles_DatabaseFailureIsInternal(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.pool.Close()
	_, err := f.svc.ListFiles(ctxAs(f.alice), connect.NewRequest(&psmithv1.ListFilesRequest{}))
	assertCode(t, err, connect.CodeInternal, "closed")
}

// --- BytesHandler ------------------------------------------------------------

func bytesServer(t *testing.T, f *fixture) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("/files/{id}", f.svc.BytesHandler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func do(t *testing.T, method, target string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, target, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, body
}

func TestBytesHandler_ServesSignedDownloads(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	data := []byte("\x89PNG pretend image bytes")
	id, err := f.svc.Store(context.Background(), f.alice.ID, "image/png", "pic.png", data)
	if err != nil {
		t.Fatalf("Store: %v", err)
	}
	srv := bytesServer(t, f)
	token := SignToken(testKey, uuid.MustParse(id), f.alice.ID, f.now.Add(time.Minute))
	target := srv.URL + "/files/" + id + "?token=" + token

	resp, body := do(t, http.MethodGet, target)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET status %d", resp.StatusCode)
	}
	if !bytes.Equal(body, data) {
		t.Errorf("body = %q, want the stored bytes", body)
	}
	if resp.Header.Get("Content-Type") != "image/png" || resp.Header.Get("Content-Length") != strconv.Itoa(len(data)) {
		t.Errorf("headers: type=%q length=%q", resp.Header.Get("Content-Type"), resp.Header.Get("Content-Length"))
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "private") {
		t.Errorf("Cache-Control = %q, a signed URL must never be shared-cacheable", cc)
	}

	// Driven through a recorder: a real server strips HEAD bodies itself,
	// which would hide a handler that streams the blob anyway.
	head := httptest.NewRequest(http.MethodHead, "/files/"+id+"?token="+token, nil)
	head.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	f.svc.BytesHandler()(rec, head)
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Errorf("HEAD status %d with %d body bytes", rec.Code, rec.Body.Len())
	}
	if rec.Header().Get("Content-Type") != "image/png" || rec.Header().Get("Content-Length") != strconv.Itoa(len(data)) {
		t.Errorf("HEAD headers: %v", rec.Header())
	}

	resp, _ = do(t, http.MethodPost, target)
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST status %d, want 405", resp.StatusCode)
	}
}

func TestBytesHandler_EveryRefusalIsA404(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	secret := []byte("alice's private document")
	id, err := f.svc.Store(ctx, f.alice.ID, "text/plain", "", secret)
	if err != nil {
		t.Fatalf("Store: %v", err)
	}
	fileID := uuid.MustParse(id)
	// A row whose blob has gone missing from storage.
	goneID, err := f.svc.Store(ctx, f.alice.ID, "text/plain", "", []byte("vanishing"))
	if err != nil {
		t.Fatalf("Store: %v", err)
	}
	if err := f.blobs.Delete(ctx, f.alice.ID, sha([]byte("vanishing"))); err != nil {
		t.Fatalf("Delete blob: %v", err)
	}
	unknown := uuid.New()
	valid := f.now.Add(time.Minute)

	cases := map[string]string{
		"malformed id":          "/files/not-a-uuid?token=" + SignToken(testKey, fileID, f.alice.ID, valid),
		"no token":              "/files/" + id,
		"garbage token":         "/files/" + id + "?token=AAAA",
		"token for other file":  "/files/" + id + "?token=" + SignToken(testKey, uuid.New(), f.alice.ID, valid),
		"wrong signing key":     "/files/" + id + "?token=" + SignToken([]byte("attacker key"), fileID, f.alice.ID, valid),
		"expired token":         "/files/" + id + "?token=" + SignToken(testKey, fileID, f.alice.ID, f.now.Add(-time.Second)),
		"token names non-owner": "/files/" + id + "?token=" + SignToken(testKey, fileID, f.bob.ID, valid),
		"no such file row":      "/files/" + unknown.String() + "?token=" + SignToken(testKey, unknown, f.alice.ID, valid),
		"blob missing":          "/files/" + goneID + "?token=" + SignToken(testKey, uuid.MustParse(goneID), f.alice.ID, valid),
	}
	srv := bytesServer(t, f)
	for name, path := range cases {
		t.Run(name, func(t *testing.T) {
			resp, body := do(t, http.MethodGet, srv.URL+path)
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("status %d, want 404", resp.StatusCode)
			}
			if bytes.Contains(body, secret) {
				t.Error("file bytes served on a refused request")
			}
		})
	}
}

// --- VerifyToken edge cases --------------------------------------------------

func TestVerifyToken_RejectsMalformedTokens(t *testing.T) {
	t.Parallel()
	key := []byte("verify-key")
	fileID, userID := uuid.New(), uuid.New()
	future := time.Now().Add(time.Hour)
	enc := func(s string) string { return encodeRaw([]byte(s)) }
	// signed builds a token with a correct HMAC over arbitrary fields, so the
	// checks after the signature comparison are the ones under test.
	signed := func(file, user, expires string) string {
		payload := strings.Join([]string{file, user, expires}, signedTokenSeparator)
		return enc(payload + signedTokenSeparator + encodeRaw(macOf(key, payload)))
	}

	cases := map[string]string{
		"not base64":           "***not base64***",
		"too few fields":       enc("a|b|c"),
		"too many fields":      enc("a|b|c|d|e"),
		"signature not base64": enc(fileID.String() + "|" + userID.String() + "|1|***"),
		"file id not a uuid":   signed("not-a-uuid", userID.String(), "9999999999"),
		"user id not a uuid":   signed(fileID.String(), "not-a-uuid", "9999999999"),
		"expiry not a number":  signed(fileID.String(), userID.String(), "tomorrow"),
	}
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := VerifyToken(key, token, fileID, time.Now())
			if err == nil || err.Error() != "invalid token" {
				t.Errorf("err = %v, want the generic \"invalid token\"", err)
			}
			if got != uuid.Nil {
				t.Errorf("a rejected token returned user %v", got)
			}
		})
	}

	// The same helper produces an accepted token when every field is sound.
	good := signed(fileID.String(), userID.String(), "9999999999")
	if got, err := VerifyToken(key, good, fileID, future); err != nil || got != userID {
		t.Errorf("well-formed token rejected: user=%v err=%v", got, err)
	}
}

func encodeRaw(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func macOf(key []byte, payload string) []byte {
	m := hmac.New(sha256.New, key)
	_, _ = m.Write([]byte(payload))
	return m.Sum(nil)
}
