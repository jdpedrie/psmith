package web

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"sync"
	"testing"
)

type errString string

func (e errString) Error() string { return string(e) }

type filePart struct {
	name, mime string
	data       []byte
}

// multipartBody builds a composer-style post: plain fields plus "file" parts.
// A part with no mime carries no Content-Type header at all.
func multipartBody(t *testing.T, fields map[string]string, files []filePart) (*bytes.Buffer, string) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range files {
		hdr := textproto.MIMEHeader{}
		hdr.Set("Content-Disposition", `form-data; name="file"; filename="`+f.name+`"`)
		if f.mime != "" {
			hdr.Set("Content-Type", f.mime)
		}
		part, err := mw.CreatePart(hdr)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(f.data)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &body, mw.FormDataContentType()
}

// plainWriter is a ResponseWriter that cannot flush, which is what an SSE
// handler must refuse.
type plainWriter struct {
	h    http.Header
	code int
	body bytes.Buffer
}

func (w *plainWriter) Header() http.Header { return w.h }
func (w *plainWriter) WriteHeader(c int) {
	if w.code == 0 {
		w.code = c
	}
}
func (w *plainWriter) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.body.Write(b)
}

// syncRecorder is a flushing ResponseWriter a test can read while the
// handler is still writing to it.
type syncRecorder struct {
	mu   sync.Mutex
	h    http.Header
	body bytes.Buffer
}

func (w *syncRecorder) Header() http.Header { return w.h }
func (w *syncRecorder) WriteHeader(int)     {}
func (w *syncRecorder) Flush()              {}
func (w *syncRecorder) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.body.Write(b)
}

func (w *syncRecorder) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.body.String()
}
