package google

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jdpedrie/psmith/server/providers"
)

// badBaseURL fails url.Parse, which is how the "build URL" branches are reached.
const badBaseURL = "http://[::1"

// closedServerURL returns the base URL of a server that has already shut
// down, so any request to it fails at the transport.
func closedServerURL(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	u := srv.URL
	srv.Close()
	return u
}

func TestSupportsFileReference(t *testing.T) {
	t.Parallel()
	d := newDriverWithBaseURL(t, "http://unused/v1beta", providers.Deps{})
	cases := map[string]bool{
		"image/png":       true,
		"IMAGE/JPEG":      true,
		"audio/mpeg":      true,
		"video/mp4":       true,
		"application/pdf": true,
		"Application/PDF": true,
		"text/plain":      false,
		"application/zip": false,
		"":                false,
	}
	for mimeType, want := range cases {
		if got := d.SupportsFileReference(mimeType); got != want {
			t.Errorf("SupportsFileReference(%q)=%v want %v", mimeType, got, want)
		}
	}
}

type uploadCapture struct {
	method      string
	path        string
	query       map[string][]string
	apiKey      string
	contentType string
	parts       []uploadPart
}

type uploadPart struct {
	contentType string
	body        string
}

// uploadServer records the multipart upload it receives and answers with
// the given status and body.
func uploadServer(t *testing.T, status int, response string) (*httptest.Server, *uploadCapture) {
	t.Helper()
	got := &uploadCapture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.method = r.Method
		got.path = r.URL.Path
		got.query = r.URL.Query()
		got.apiKey = r.Header.Get("x-goog-api-key")
		got.contentType = r.Header.Get("Content-Type")
		mediaType, params, err := mime.ParseMediaType(got.contentType)
		if err != nil || mediaType != "multipart/related" {
			t.Errorf("Content-Type=%q, want multipart/related (err=%v)", got.contentType, err)
		} else {
			mr := multipart.NewReader(r.Body, params["boundary"])
			for {
				p, perr := mr.NextPart()
				if perr == io.EOF {
					break
				}
				if perr != nil {
					t.Errorf("read multipart part: %v", perr)
					break
				}
				b, _ := io.ReadAll(p)
				got.parts = append(got.parts, uploadPart{
					contentType: p.Header.Get("Content-Type"),
					body:        string(b),
				})
			}
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

func TestUploadFile_SendsMultipartAndReturnsURI(t *testing.T) {
	t.Parallel()
	srv, got := uploadServer(t, http.StatusOK, `{"file":{
		"name":"files/abc",
		"uri":"https://generativelanguage.googleapis.com/v1beta/files/abc",
		"mimeType":"image/png",
		"expirationTime":"2026-03-04T05:06:07Z",
		"state":"ACTIVE"}}`)
	d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})

	payload := []byte("\x89PNG\r\n--not-a-boundary\r\nbytes")
	uri, expires, err := d.UploadFile(context.Background(), "image/png", "cat.png", payload)
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if uri != "https://generativelanguage.googleapis.com/v1beta/files/abc" {
		t.Errorf("uri=%q, want the file's uri (not its name)", uri)
	}
	if want := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC); !expires.Equal(want) {
		t.Errorf("expires=%v want %v", expires, want)
	}

	if got.method != http.MethodPost {
		t.Errorf("method=%s want POST", got.method)
	}
	if got.path != "/upload/v1beta/files" {
		t.Errorf("path=%q want /upload/v1beta/files", got.path)
	}
	if v := got.query["uploadType"]; len(v) != 1 || v[0] != "multipart" {
		t.Errorf("uploadType=%v want [multipart]", v)
	}
	if v, ok := got.query["key"]; ok {
		t.Errorf("API key leaked into query string: %v", v)
	}
	if got.apiKey != "test-key" {
		t.Errorf("x-goog-api-key=%q want test-key", got.apiKey)
	}
	if len(got.parts) != 2 {
		t.Fatalf("got %d multipart parts, want 2: %+v", len(got.parts), got.parts)
	}
	if ct := got.parts[0].contentType; ct != "application/json; charset=UTF-8" {
		t.Errorf("metadata part Content-Type=%q", ct)
	}
	var meta map[string]map[string]string
	if err := json.Unmarshal([]byte(got.parts[0].body), &meta); err != nil {
		t.Fatalf("metadata part is not JSON: %v: %q", err, got.parts[0].body)
	}
	if meta["file"]["display_name"] != "cat.png" || len(meta) != 1 || len(meta["file"]) != 1 {
		t.Errorf("metadata=%v, want only file.display_name=cat.png", meta)
	}
	if ct := got.parts[1].contentType; ct != "image/png" {
		t.Errorf("data part Content-Type=%q want image/png", ct)
	}
	if got.parts[1].body != string(payload) {
		t.Errorf("data part=%q want %q", got.parts[1].body, payload)
	}
}

func TestUploadFile_DefaultsFilenameAndToleratesMissingMetadata(t *testing.T) {
	t.Parallel()
	// No state and an unparseable expiry: the upload still succeeds, with
	// no expiry reported.
	srv, got := uploadServer(t, http.StatusCreated,
		`{"file":{"uri":"files/u1","expirationTime":"next tuesday"}}`)
	d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})

	uri, expires, err := d.UploadFile(context.Background(), "application/pdf", "", []byte("%PDF"))
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if uri != "files/u1" {
		t.Errorf("uri=%q want files/u1", uri)
	}
	if !expires.IsZero() {
		t.Errorf("expires=%v, want zero for an unparseable expirationTime", expires)
	}
	if len(got.parts) != 2 || !strings.Contains(got.parts[0].body, `"display_name":"attachment"`) {
		t.Errorf("metadata part should default display_name to attachment: %+v", got.parts)
	}
}

func TestUploadFile_LowercaseActiveStateIsReferenceable(t *testing.T) {
	t.Parallel()
	srv, _ := uploadServer(t, http.StatusOK, `{"file":{"uri":"files/u2","state":"active"}}`)
	d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})

	uri, _, err := d.UploadFile(context.Background(), "image/png", "a.png", []byte("x"))
	if err != nil || uri != "files/u2" {
		t.Fatalf("uri=%q err=%v, want files/u2 and no error", uri, err)
	}
}

func TestUploadFile_RejectsEmptyDataWithoutCallingUpstream(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
	}))
	defer srv.Close()
	d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})

	uri, expires, err := d.UploadFile(context.Background(), "image/png", "a.png", nil)
	if err == nil || !strings.Contains(err.Error(), "empty file") {
		t.Fatalf("err=%v, want an empty-file refusal", err)
	}
	if uri != "" || !expires.IsZero() {
		t.Errorf("uri=%q expires=%v, want zero values on error", uri, expires)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("upstream was called %d times for an empty file", n)
	}
}

func TestUploadFile_UpstreamFailures(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("e", 300)
	cases := []struct {
		name     string
		status   int
		response string
		wantErr  string
	}{
		{"http error carries status and body", http.StatusForbidden, "quota exceeded", "403 Forbidden: quota exceeded"},
		{"http error body is truncated to 200 bytes", http.StatusInternalServerError, long, ": " + strings.Repeat("e", 200) + "…"},
		{"response is not json", http.StatusOK, "<html>", "decode upload response"},
		{"response has no uri", http.StatusOK, `{"file":{"name":"files/abc","state":"ACTIVE"}}`, "upload returned no uri"},
		{"file still processing", http.StatusOK, `{"file":{"uri":"files/abc","state":"processing"}}`, "uploaded file is PROCESSING, not yet referenceable"},
		{"file failed", http.StatusOK, `{"file":{"uri":"files/abc","state":"FAILED"}}`, "uploaded file is FAILED"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, _ := uploadServer(t, tc.status, tc.response)
			d := newDriverWithBaseURL(t, srv.URL+"/v1beta", providers.Deps{})

			uri, expires, err := d.UploadFile(context.Background(), "image/png", "a.png", []byte("x"))
			if err == nil {
				t.Fatalf("want error containing %q, got uri=%q", tc.wantErr, uri)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err=%q, want it to contain %q", err, tc.wantErr)
			}
			if strings.Contains(err.Error(), strings.Repeat("e", 201)) {
				t.Errorf("error body not truncated: %d bytes", len(err.Error()))
			}
			if uri != "" || !expires.IsZero() {
				t.Errorf("uri=%q expires=%v, want zero values on error", uri, expires)
			}
		})
	}
}

func TestUploadFile_TransportErrorDoesNotLeakAPIKey(t *testing.T) {
	t.Parallel()
	d := newDriverWithBaseURL(t, closedServerURL(t)+"/v1beta", providers.Deps{})

	_, _, err := d.UploadFile(context.Background(), "image/png", "a.png", []byte("x"))
	if err == nil || !strings.Contains(err.Error(), "google: upload file:") {
		t.Fatalf("err=%v, want a wrapped transport error", err)
	}
	if strings.Contains(err.Error(), "test-key") {
		t.Errorf("transport error leaks the API key: %v", err)
	}
}

func TestUploadFile_UnparseableBaseURL(t *testing.T) {
	t.Parallel()
	d := newDriverWithBaseURL(t, badBaseURL, providers.Deps{})
	if _, _, err := d.UploadFile(context.Background(), "image/png", "a.png", []byte("x")); err == nil {
		t.Fatal("want an error for an unparseable base URL")
	}
}

func TestTruncate(t *testing.T) {
	t.Parallel()
	if got := truncate("abc", 3); got != "abc" {
		t.Errorf("truncate at exact length=%q want abc", got)
	}
	if got := truncate("abcd", 3); got != "abc…" {
		t.Errorf("truncate=%q want abc…", got)
	}
}
