package speech

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestProviderStatusError_Message(t *testing.T) {
	t.Parallel()
	err := &ProviderStatusError{StatusCode: 503, Excerpt: "overloaded"}
	if got := err.Error(); got != "speech: provider returned 503: overloaded" {
		t.Errorf("Error()=%q", got)
	}
}

func TestCheckHTTPResponse(t *testing.T) {
	t.Parallel()

	ok := &http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader("pcm"))}
	body, err := CheckHTTPResponse(ok)
	if err != nil {
		t.Fatalf("2xx: %v", err)
	}
	if got, _ := io.ReadAll(body); string(got) != "pcm" {
		t.Errorf("2xx body=%q; the caller must receive it unread", got)
	}

	closed := &closeSpy{Reader: strings.NewReader("  " + strings.Repeat("x", 600) + "  ")}
	_, err = CheckHTTPResponse(&http.Response{StatusCode: 429, Body: closed})
	var pse *ProviderStatusError
	if !errors.As(err, &pse) {
		t.Fatalf("want *ProviderStatusError, got %T %v", err, err)
	}
	if pse.StatusCode != 429 {
		t.Errorf("status=%d", pse.StatusCode)
	}
	// 512 bytes read, of which the two leading spaces trim away.
	if len(pse.Excerpt) != 510 || strings.TrimSpace(pse.Excerpt) != pse.Excerpt {
		t.Errorf("excerpt len=%d (want 510, bounded and trimmed)", len(pse.Excerpt))
	}
	if !closed.closed {
		t.Error("error path must close the body")
	}

	for _, code := range []int{199, 300, 404} {
		if _, err := CheckHTTPResponse(&http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(""))}); err == nil {
			t.Errorf("status %d should be an error", code)
		}
	}
}

type closeSpy struct {
	io.Reader
	closed bool
}

func (c *closeSpy) Close() error { c.closed = true; return nil }

func TestRunHTTPSegments_SkipsBlankSegmentsAndFramesLargeBodies(t *testing.T) {
	t.Parallel()
	var fetched []string
	big := strings.Repeat("a", frameSize+100)
	fetch := func(_ context.Context, seg string) (io.ReadCloser, error) {
		fetched = append(fetched, seg)
		return io.NopCloser(strings.NewReader(big)), nil
	}
	frames, errs := RunHTTPSegments(t.Context(), segmentsChan("", "  \n\t", "real"), fetch)
	var sizes []int
	for f := range frames {
		sizes = append(sizes, len(f.PCM))
	}
	if err := <-errs; err != nil {
		t.Fatalf("err=%v", err)
	}
	if len(fetched) != 1 || fetched[0] != "real" {
		t.Errorf("fetched=%q; blank segments must not reach the provider", fetched)
	}
	if len(sizes) != 2 || sizes[0] != frameSize || sizes[1] != 100 {
		t.Errorf("frame sizes=%v want [%d 100]", sizes, frameSize)
	}
}

func TestRunHTTPSegments_CancelledContextIsTerminalError(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// in never closes and never yields: only cancellation can end the run.
	in := make(chan string)
	frames, errs := RunHTTPSegments(ctx, in, func(context.Context, string) (io.ReadCloser, error) {
		t.Error("fetch called after cancellation")
		return nil, errors.New("unreachable")
	})
	audio, err := collectAudio(frames, errs)
	if !errors.Is(err, context.Canceled) || len(audio) != 0 {
		t.Errorf("err=%v audio=%d bytes", err, len(audio))
	}
}

// A consumer that stops reading must not strand the producer: cancellation
// unblocks the frame send.
func TestRunHTTPSegments_CancelWhileConsumerStalled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Far more than the frame channel can buffer.
	body := strings.NewReader(strings.Repeat("a", frameSize*16))
	frames, errs := RunHTTPSegments(ctx, segmentsChan("seg"), func(context.Context, string) (io.ReadCloser, error) {
		return io.NopCloser(body), nil
	})
	<-frames
	cancel()
	if err := <-errs; !errors.Is(err, context.Canceled) {
		t.Errorf("err=%v want context.Canceled", err)
	}
	for range frames {
	}
}

type failingBody struct {
	first []byte
	sent  bool
}

func (f *failingBody) Read(p []byte) (int, error) {
	if !f.sent {
		f.sent = true
		return copy(p, f.first), nil
	}
	return 0, errors.New("connection reset")
}
func (f *failingBody) Close() error { return nil }

// A body that dies mid-stream delivers what it had, then fails without a
// re-fetch (replaying would duplicate audio already heard).
func TestRunHTTPSegments_MidBodyFailureIsNotRetried(t *testing.T) {
	t.Parallel()
	calls := 0
	frames, errs := RunHTTPSegments(t.Context(), segmentsChan("seg", "never"), func(context.Context, string) (io.ReadCloser, error) {
		calls++
		return &failingBody{first: []byte("partial")}, nil
	})
	audio, err := collectAudio(frames, errs)
	if err == nil || !strings.Contains(err.Error(), "speech: read audio: connection reset") {
		t.Fatalf("err=%v", err)
	}
	if string(audio) != "partial" {
		t.Errorf("audio=%q want the bytes read before the failure", audio)
	}
	if calls != 1 {
		t.Errorf("fetch calls=%d want 1", calls)
	}
}

// A context cancelled during an attempt ends the retry loop with that
// attempt's error.
func TestRunHTTPSegments_CancelStopsRetries(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	fetch := func(context.Context, string) (io.ReadCloser, error) {
		calls++
		if calls == 2 {
			// Second attempt: cancel inside the fetch so the retry
			// check sees a dead context and stops immediately.
			cancel()
		}
		return nil, errors.New("dial tcp: connection refused")
	}
	frames, errs := RunHTTPSegments(ctx, segmentsChan("seg"), fetch)
	_, err := collectAudio(frames, errs)
	if err == nil || err.Error() != "dial tcp: connection refused" {
		t.Errorf("err=%v want the fetch error from the cancelled attempt", err)
	}
	if calls != 2 {
		t.Errorf("calls=%d want 2 (a network error is retried once, then cancellation stops it)", calls)
	}
}

func TestRetryableFetchError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err  error
		want bool
	}{
		{&ProviderStatusError{StatusCode: 500}, true},
		{&ProviderStatusError{StatusCode: 503}, true},
		{&ProviderStatusError{StatusCode: 429}, true},
		{&ProviderStatusError{StatusCode: 400}, false},
		{&ProviderStatusError{StatusCode: 404}, false},
		{errors.New("eof"), true},
	}
	for _, tc := range cases {
		if got := retryableFetchError(tc.err); got != tc.want {
			t.Errorf("retryable(%v)=%v want %v", tc.err, got, tc.want)
		}
	}
}

func TestFetchWithRetry_CancelWhileWaiting(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	_, err := fetchWithRetry(ctx, "seg", func(context.Context, string) (io.ReadCloser, error) {
		calls++
		// Cancel shortly after this attempt returns, while the loop
		// sits in its backoff wait (hundreds of milliseconds).
		time.AfterFunc(20*time.Millisecond, cancel)
		return nil, &ProviderStatusError{StatusCode: 500}
	})
	// On a starved machine the cancel can land before the wait begins,
	// in which case the attempt's own error comes back. Either way the
	// loop must not try again.
	var pse *ProviderStatusError
	if !errors.Is(err, context.Canceled) && !errors.As(err, &pse) {
		t.Errorf("err=%v", err)
	}
	if calls != 1 {
		t.Errorf("calls=%d want 1; cancellation must stop the retry loop", calls)
	}
}

func TestRegister_DuplicatePanicsAndKindsLists(t *testing.T) {
	t.Parallel()
	Register("cov-dup-kind", func(json.RawMessage) (Synthesizer, error) { return nopSynth{}, nil })
	found := false
	for _, k := range Kinds() {
		if k == "cov-dup-kind" {
			found = true
		}
	}
	if !found {
		t.Errorf("Kinds()=%v missing the registered kind", Kinds())
	}
	defer func() {
		r := recover()
		if r == nil || !strings.Contains(r.(string), `duplicate registration for "cov-dup-kind"`) {
			t.Errorf("recover=%v", r)
		}
	}()
	Register("cov-dup-kind", func(json.RawMessage) (Synthesizer, error) { return nopSynth{}, nil })
}

func TestNormalizeMarkdown_BlockKinds(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, in, want string }{
		{"thematic break is silent", "Before\n\n---\n\nAfter", "Before.\n\nAfter."},
		{"html block is silent", "<div>\nmarkup\n</div>\n\nSpoken", "Spoken."},
		{"blockquote speaks its paragraphs", "> Quoted line\n>\n> Second", "Quoted line.\n\nSecond."},
		{"indented code announced", "Intro\n\n    x := 1\n", "Intro.\n\nCode omitted."},
		{"soft line break becomes a space", "one\ntwo", "one two."},
		{"hard line break becomes a space", "one  \ntwo", "one two."},
		{"autolink announces itself", "See https://example.com now", "See link now."},
		{"image announces itself", "Look ![alt text](a.png) here", "Look Image here."},
		{"raw inline html dropped", "a <b>bold</b> c", "a bold c."},
		{"existing punctuation kept", "Really?\n\nYes!\n\nNote:\n\nThen;", "Really?\n\nYes!\n\nNote:\n\nThen;"},
		{"strikethrough text spoken", "~~gone~~ stays", "gone stays."},
		{"nested list items", "- a\n  - b\n- c", "a.\n\nb.\n\nc."},
		{"empty heading dropped", "#\n\ntext", "text."},
		{"empty input", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := NormalizeMarkdown(tc.in); got != tc.want {
				t.Errorf("NormalizeMarkdown(%q)\n got %q\nwant %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestEnsureTerminated_Empty(t *testing.T) {
	t.Parallel()
	if got := ensureTerminated(""); got != "" {
		t.Errorf("ensureTerminated(\"\")=%q; an empty block must stay empty", got)
	}
}

func TestSegmenter_LeadingBlankLinesDropped(t *testing.T) {
	t.Parallel()
	var s Segmenter
	got := s.Write("\n\n\n\nFirst para\n\nSecond")
	if len(got) != 1 || got[0] != "First para" {
		t.Errorf("segments=%q", got)
	}
	if tail := s.Flush(); tail != "Second" {
		t.Errorf("tail=%q", tail)
	}
	if again := s.Flush(); again != "" {
		t.Errorf("Flush after Flush=%q; the segmenter must reset", again)
	}
}

func TestSegmenter_WaitsWhenTerminatorIsLastByte(t *testing.T) {
	t.Parallel()
	var s Segmenter
	long := "This sentence is comfortably past the minimum length."
	if got := s.Write(long); len(got) != 0 {
		t.Fatalf("a trailing terminator can't be judged a boundary yet; got %q", got)
	}
	got := s.Write(" Next")
	if len(got) != 1 || got[0] != long {
		t.Errorf("segments=%q", got)
	}
}

func TestSegmenter_ClosingQuotesStayWithSentence(t *testing.T) {
	t.Parallel()
	got := SegmentAll(`He asked, "are you really sure about that?!" Then she left the room quickly.`)
	want := []string{`He asked, "are you really sure about that?!"`, "Then she left the room quickly."}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("segments=%q want %q", got, want)
	}
}

func TestSegmenter_RunawayTextWithoutSpacesCutsAtCap(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("x", maxSegmentChars+50)
	got := SegmentAll(text)
	if len(got) != 2 || len(got[0]) != maxSegmentChars || len(got[1]) != 50 {
		lens := []int{}
		for _, g := range got {
			lens = append(lens, len(g))
		}
		t.Errorf("segment lengths=%v want [%d 50]", lens, maxSegmentChars)
	}
}
